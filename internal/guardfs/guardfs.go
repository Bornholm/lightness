// Package guardfs enforces the write-after-read rule on a filesystem of the
// shell.
//
// Everything that changes a file goes through vfs.FileSystem: the tools, the
// redirections of the shell, sed -i, mv, rm, cp, tee. Guarding that one
// interface covers them all, with no list of commands to keep up to date.
package guardfs

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bornholm/hardness/vfs"
	"github.com/bornholm/lightness/internal/war"
)

// Mutation says who first changed a path since the last report, and which
// version they had read. The server checks it again when the change is
// published.
type Mutation struct {
	Origin war.Actor `json:"origin"`
	// ReadVersion is the version the agent knew when the path was first
	// changed. Empty for a human, and for a path that did not exist.
	ReadVersion string `json:"read_version,omitempty"`
}

// FS wraps a filesystem. The actor of the request in progress decides what
// is checked and what is recorded.
type FS struct {
	inner vfs.FileSystem

	// mu guards the fields below. The stages of a pipeline run in
	// separate goroutines.
	mu    sync.Mutex
	actor war.Actor
	reads *war.Reads
	// pending holds what the request in progress has read. It counts
	// once the request is over, see EndRequest.
	pending map[string]string
	// versions caches the version of files. Every change goes through
	// this type, which drops the entries it makes stale.
	versions  map[string]string
	mutations map[string]Mutation
	// written holds the version of the files an extension or a server
	// tool wrote last. One may replace its own output while nobody
	// changed it since: that version is then still the current one. It
	// lasts as long as the tab, like what it protects against.
	written map[string]string
	// refused holds the changes the rule refused during the request in
	// progress, see TakeRefusals.
	refused map[string]Refusal
}

// Refusal is a change of a file the rule refused.
type Refusal struct {
	Path string
	Err  error
	// ReadHere tells the agent read the file in the same request: the read
	// had not counted yet.
	ReadHere bool
}

// New guards inner. Requests are the agent's until SetActor says otherwise.
func New(inner vfs.FileSystem) *FS {
	return &FS{
		inner:     inner,
		actor:     war.Agent,
		reads:     war.NewReads(),
		pending:   map[string]string{},
		versions:  map[string]string{},
		mutations: map[string]Mutation{},
		written:   map[string]string{},
		refused:   map[string]Refusal{},
	}
}

// SetActor names who performs the next operations.
func (g *FS) SetActor(actor war.Actor) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.actor = actor
}

// EndRequest makes the reads of the request that just ended count.
//
// A script that reads a file and writes it in one go has not shown the
// content to the agent: the agent decided to write before seeing anything.
// That is what sed -i does, and "cat f > /dev/null; echo x > f" too. So a
// read opens the right to write only in a later request, once its output
// went back to the agent.
func (g *FS) EndRequest() {
	g.mu.Lock()
	defer g.mu.Unlock()

	for p, version := range g.pending {
		// Only if the file is still the one that was read: the request
		// may have changed it afterwards.
		if current, err := g.version(p); err == nil && current == version {
			g.reads.Record(p, version)
		}
	}

	g.pending = map[string]string{}
	// A refusal belongs to its request: one that nobody took, of a
	// write_file for one, which says so itself, does not reach the next.
	g.refused = map[string]Refusal{}
}

// TakeRefusals returns the changes the rule refused since the last call, by
// path, and forgets them. Call it before EndRequest, which forgets what the
// request read.
//
// A WebAssembly module tells its user only an errno: the reason, and the
// file, reach the agent through them.
func (g *FS) TakeRefusals() []Refusal {
	g.mu.Lock()
	defer g.mu.Unlock()

	taken := make([]Refusal, 0, len(g.refused))
	for _, refusal := range g.refused {
		taken = append(taken, refusal)
	}

	sort.Slice(taken, func(i, j int) bool { return taken[i].Path < taken[j].Path })
	g.refused = map[string]Refusal{}

	return taken
}

// Reads returns a copy of what the agent has read.
func (g *FS) Reads() map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.reads.Export()
}

// LoadReads replaces what the agent has read, when a saved state comes back.
func (g *FS) LoadReads(reads map[string]string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.reads.Load(reads)
}

// TakeMutations returns the mutations since the last call, and forgets them.
func (g *FS) TakeMutations() map[string]Mutation {
	g.mu.Lock()
	defer g.mu.Unlock()

	taken := g.mutations
	g.mutations = map[string]Mutation{}

	return taken
}

// version returns the version of the file at p. The caller holds mu.
func (g *FS) version(p string) (string, error) {
	if cached, ok := g.versions[p]; ok {
		return cached, nil
	}

	data, err := vfs.ReadFile(g.inner, p)
	if err != nil {
		return "", err
	}

	version := war.VersionOf(data)
	g.versions[p] = version

	return version, nil
}

// invalidate drops the cached version of p and of everything below it. The
// caller holds mu.
func (g *FS) invalidate(p string) {
	delete(g.versions, p)

	prefix := strings.TrimSuffix(p, "/") + "/"
	for cached := range g.versions {
		if strings.HasPrefix(cached, prefix) {
			delete(g.versions, cached)
		}
	}
}

// isFile tells whether p is an existing regular file.
func (g *FS) isFile(p string) bool {
	info, err := g.inner.Stat(p)

	return err == nil && !info.IsDir()
}

// allow checks that the current actor may change the existing file p, and
// notes the mutation. op names the operation in the error. The caller holds
// mu.
func (g *FS) allow(op, p string, existed bool) error {
	if g.actor == war.System {
		return nil
	}

	mutation := Mutation{Origin: g.actor}

	if existed && g.actor.NeedsRead() {
		current, err := g.version(p)
		if err != nil {
			return err
		}

		if err := g.reads.Check(p, current); err != nil && (g.actor != war.Plugin || g.written[p] != current) {
			if g.actor == war.Agent {
				_, here := g.pending[p]
				g.refused[p] = Refusal{Path: p, Err: err, ReadHere: here}
			}

			return &fs.PathError{Op: op, Path: p, Err: err}
		}

		mutation.ReadVersion = current
	}

	// The first change since the last report decides: it is the one made
	// against the published version.
	if _, seen := g.mutations[p]; !seen {
		g.mutations[p] = mutation
	}

	return nil
}

// files returns the regular files at or below p.
func (g *FS) files(p string) ([]string, error) {
	info, err := g.inner.Stat(p)
	if err != nil {
		return nil, err
	}

	if !info.IsDir() {
		return []string{p}, nil
	}

	entries, err := g.inner.ReadDir(p)
	if err != nil {
		return nil, err
	}

	var found []string

	for _, entry := range entries {
		below, err := g.files(path.Join(p, entry.Name()))
		if err != nil {
			return nil, err
		}

		found = append(found, below...)
	}

	return found, nil
}

func (g *FS) Stat(p string) (fs.FileInfo, error) { return g.inner.Stat(p) }

func (g *FS) ReadDir(p string) ([]fs.DirEntry, error) { return g.inner.ReadDir(p) }

func (g *FS) Mkdir(p string, perm fs.FileMode) error { return g.inner.Mkdir(p, perm) }

func (g *FS) OpenFile(p string, flag int, perm fs.FileMode) (vfs.File, error) {
	p = vfs.Clean(p)
	// The access mode is compared, not tested bit by bit: under WASI
	// O_RDONLY is not zero and O_RDWR is O_RDONLY|O_WRONLY. The inner
	// filesystem reads the flags the same way, and only truncates or
	// appends through a writable file.
	access := flag & (os.O_RDONLY | os.O_WRONLY | os.O_RDWR)
	writing := access == os.O_WRONLY || access == os.O_RDWR
	reading := access == os.O_RDONLY || access == os.O_RDWR

	g.mu.Lock()
	actor := g.actor

	// A file that exists, opened for reading and writing without being
	// truncated, changes at its first write only. The check waits for it:
	// a WebAssembly module built by Go opens every file that way, even to
	// read it, and must still be able to read a file nobody wrote.
	deferred := false

	if writing {
		existed := g.isFile(p)
		deferred = existed && access == os.O_RDWR && flag&os.O_TRUNC == 0

		// A new file is free to create. Opening one that exists for
		// writing is the start of a change, even if nothing is written:
		// a truncation needs no Write.
		if !deferred {
			if err := g.allow("open", p, existed); err != nil {
				g.mu.Unlock()

				return nil, err
			}
		}
	}
	g.mu.Unlock()

	inner, err := g.inner.OpenFile(p, flag, perm)
	if err != nil {
		return nil, err
	}

	if writing && !deferred {
		g.mu.Lock()
		g.invalidate(p)
		g.mu.Unlock()
	}

	return &file{File: inner, fs: g, path: p, actor: actor, reading: reading, writing: writing && !deferred, deferred: deferred}, nil
}

func (g *FS) Remove(p string) error {
	p = vfs.Clean(p)

	g.mu.Lock()
	defer g.mu.Unlock()

	existed := g.isFile(p)
	if existed {
		if err := g.allow("remove", p, true); err != nil {
			return err
		}
	}

	if err := g.inner.Remove(p); err != nil {
		return err
	}

	g.invalidate(p)
	g.reads.Forget(p)
	delete(g.written, p)

	return nil
}

func (g *FS) Rename(oldPath, newPath string) error {
	oldPath, newPath = vfs.Clean(oldPath), vfs.Clean(newPath)

	g.mu.Lock()
	defer g.mu.Unlock()

	moved, err := g.files(oldPath)
	if err != nil {
		return err
	}

	// Moving a file takes it away from its path: it is a change of every
	// file moved, and of the file replaced at the destination.
	for _, p := range moved {
		if err := g.allow("rename", p, true); err != nil {
			return err
		}
	}

	if g.isFile(newPath) {
		if err := g.allow("rename", newPath, true); err != nil {
			return err
		}
	}

	if err := g.inner.Rename(oldPath, newPath); err != nil {
		return err
	}

	for _, p := range moved {
		target := newPath + strings.TrimPrefix(p, oldPath)

		// The content did not change: what the agent knew of the file
		// is still true at its new path.
		known := g.reads.Version(p)
		g.reads.Forget(p)

		// So is what a plugin wrote, whoever moves the file.
		wrote, ok := g.written[p]
		delete(g.written, p)
		delete(g.written, target)

		if ok {
			g.written[target] = wrote
		}

		if g.actor.Records() && known != "" {
			g.reads.Record(target, known)
		} else if g.actor != war.System {
			g.reads.Forget(target)
		}

		if g.actor != war.System {
			if _, seen := g.mutations[target]; !seen {
				g.mutations[target] = Mutation{Origin: g.actor}
			}
		}
	}

	g.invalidate(oldPath)
	g.invalidate(newPath)

	return nil
}

func (g *FS) Chtimes(p string, mtime time.Time) error {
	p = vfs.Clean(p)

	g.mu.Lock()
	defer g.mu.Unlock()

	if g.isFile(p) {
		if err := g.allow("chtimes", p, true); err != nil {
			return err
		}
	}

	return g.inner.Chtimes(p, mtime)
}

func (g *FS) Chmod(p string, mode fs.FileMode) error {
	p = vfs.Clean(p)

	g.mu.Lock()
	defer g.mu.Unlock()

	if g.isFile(p) {
		if err := g.allow("chmod", p, true); err != nil {
			return err
		}
	}

	return g.inner.Chmod(p, mode)
}

// Sibling and ReplaceWith let a restore swap the whole tree at once, without
// the copy hardness makes of a filesystem that cannot do it.
func (g *FS) Sibling() *vfs.Memory {
	if replaceable, ok := g.inner.(vfs.Replaceable); ok {
		return replaceable.Sibling()
	}

	return vfs.NewMemory(vfs.MemoryOptions{})
}

// ReplaceWith puts the tree of other in place of the files. Only the
// application may do it: it goes around every check of the guard. The files
// are all new, so what the agent had read is forgotten, as when a restore
// removed them one by one. The mutations not yet reported are kept.
func (g *FS) ReplaceWith(other *vfs.Memory) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.actor != war.System {
		return errors.New("only the application replaces the files")
	}

	replaceable, ok := g.inner.(vfs.Replaceable)
	if !ok {
		return errors.ErrUnsupported
	}

	if err := replaceable.ReplaceWith(other); err != nil {
		return err
	}

	g.versions = map[string]string{}
	g.pending = map[string]string{}
	g.written = map[string]string{}
	g.refused = map[string]Refusal{}
	g.reads.Load(nil)

	return nil
}

// Generation and ChangedSince pass the change tracking of the inner
// filesystem through, so the session still reports what changed.
func (g *FS) Generation() uint64 {
	if tracker, ok := g.inner.(vfs.ChangeTracker); ok {
		return tracker.Generation()
	}

	return 0
}

func (g *FS) ChangedSince(since uint64) []string {
	if tracker, ok := g.inner.(vfs.ChangeTracker); ok {
		return tracker.ChangedSince(since)
	}

	return nil
}

// Now passes the clock of the inner filesystem through.
func (g *FS) Now() time.Time {
	if clock, ok := g.inner.(vfs.Clock); ok {
		return clock.Now()
	}

	return time.Now()
}

var (
	_ vfs.FileSystem    = &FS{}
	_ vfs.ChangeTracker = &FS{}
	_ vfs.Replaceable   = &FS{}
	_ vfs.Clock         = &FS{}
)

// file watches one open file, to know whether it was read to its end and
// whether it was written.
type file struct {
	vfs.File
	fs      *FS
	path    string
	actor   war.Actor
	reading bool
	// writing tells the file was opened to be changed, or was changed.
	writing bool
	// deferred tells the check of the change waits for the first write.
	deferred bool
	// read counts the bytes read, eof tells the end was reached.
	read int64
	eof  bool
}

// change starts a change of the open file. The first one of a file whose
// check was deferred is where the guard decides. Write, WriteAt and Truncate
// are the only ways to change an open file: the wrapper shows no other
// method of the file it holds.
func (f *file) change(op string) error {
	// A file opened for reading was not checked: the guard refuses the
	// change itself, whatever the file it holds would answer.
	if !f.writing && !f.deferred {
		return &fs.PathError{Op: op, Path: f.path, Err: fs.ErrPermission}
	}

	if !f.deferred {
		return nil
	}

	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	if err := f.fs.allow(op, f.path, true); err != nil {
		return err
	}

	f.deferred, f.writing = false, true
	f.fs.invalidate(f.path)

	return nil
}

func (f *file) Write(p []byte) (int, error) {
	if err := f.change("write"); err != nil {
		return 0, err
	}

	return f.File.Write(p)
}

// WriteAt writes at an offset, which is how a WebAssembly module writes.
func (f *file) WriteAt(p []byte, off int64) (int, error) {
	at, ok := f.File.(io.WriterAt)
	if !ok {
		return 0, errors.ErrUnsupported
	}

	if err := f.change("write"); err != nil {
		return 0, err
	}

	return at.WriteAt(p, off)
}

// Truncate sets the size of the file, as a WebAssembly module may ask.
func (f *file) Truncate(size int64) error {
	truncater, ok := f.File.(interface{ Truncate(size int64) error })
	if !ok {
		return errors.ErrUnsupported
	}

	if err := f.change("truncate"); err != nil {
		return err
	}

	return truncater.Truncate(size)
}

func (f *file) Read(p []byte) (int, error) {
	n, err := f.File.Read(p)
	f.read += int64(n)

	if err == io.EOF {
		f.eof = true
	}

	return n, err
}

// ReadAt reads at an offset, which is how the application reads a file in
// parts. A read that reaches the end of the file counts like any other.
func (f *file) ReadAt(p []byte, off int64) (int, error) {
	at, ok := f.File.(io.ReaderAt)
	if !ok {
		return 0, errors.ErrUnsupported
	}

	n, err := at.ReadAt(p, off)
	if end := off + int64(n); end > f.read {
		f.read = end
	}

	if err == io.EOF {
		f.eof = true
	}

	return n, err
}

func (f *file) Close() error {
	// A read counts when it went to the end of the file. Opening a file,
	// or reading its first lines, is not knowing its content.
	complete := f.eof
	if f.reading && !complete {
		if info, err := f.Stat(); err == nil && f.read >= info.Size() {
			complete = true
		}
	}

	err := f.File.Close()

	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	if f.writing {
		f.fs.invalidate(f.path)
	}

	if err == nil && f.writing && f.actor == war.Plugin {
		if version, verr := f.fs.version(f.path); verr == nil {
			f.fs.written[f.path] = version
		}
	}

	if err != nil || !f.actor.Records() {
		return err
	}

	version, verr := f.fs.version(f.path)

	switch {
	case verr != nil:
	case f.writing:
		// The agent knows a version it wrote, at once: it may go on
		// working on its own file within the same script.
		f.fs.reads.Record(f.path, version)
		delete(f.fs.pending, f.path)
	case complete:
		f.fs.pending[f.path] = version
	}

	return err
}
