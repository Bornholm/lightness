package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/port"
)

// ShellModuleError is a refusal the administrator can act on. Its message
// is shown as it is.
type ShellModuleError struct {
	Message string
}

func (e *ShellModuleError) Error() string { return "shell module refused: " + e.Message }

func refuseModule(format string, args ...any) error {
	return errors.WithStack(&ShellModuleError{Message: fmt.Sprintf(format, args...)})
}

// ShellModules keeps the WebAssembly modules an administrator adds to the
// shell as commands. The browser of each user runs them: the server only
// stores and serves their code.
type ShellModules struct {
	Store port.ShellModuleStore
	Now   func() time.Time
	// CommandTaken tells whether a name is a command of the shell itself.
	// A module of that name would keep the shell from starting.
	CommandTaken func(name string) bool
}

func (m *ShellModules) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}

	return time.Now()
}

func (m *ShellModules) taken(name string) bool {
	return name == model.WasmCommand || m.CommandTaken != nil && m.CommandTaken(name)
}

// List returns the catalogue, by name.
func (m *ShellModules) List(ctx context.Context) ([]model.ShellModule, error) {
	modules, err := m.Store.ListShellModules(ctx)

	return modules, errors.WithStack(err)
}

// ModuleBase is the base of a module: a tar archive, gzipped or not, that
// the shell unpacks below Path, for the module to read.
type ModuleBase struct {
	Path    string
	Archive []byte
}

// ModuleCollections says which collections of the definitions directory a
// module reads: those of Kind, each mounted in its own directory below
// Path, where the shell unpacks a base.
type ModuleCollections struct {
	Kind string
	Path string
}

// Install adds a module to the catalogue, or replaces the code, the base,
// the collections and the description of the one of that name. base and
// collections are nil for a module without them. A new module starts
// disabled, for an administrator to enable: it is code that runs in the
// browser of the users. A replaced one keeps its state.
func (m *ShellModules) Install(ctx context.Context, name, description string, code []byte, base *ModuleBase, collections *ModuleCollections) (*model.ShellModule, error) {
	name, description = strings.TrimSpace(name), strings.TrimSpace(description)

	if err := m.Check(name, description, code); err != nil {
		return nil, err
	}

	if err := CheckModuleBase(base); err != nil {
		return nil, err
	}

	if err := CheckModuleCollections(collections); err != nil {
		return nil, err
	}

	sum := sha256.Sum256(code)
	now := m.now()
	module := &model.ShellModule{
		Name: name, Description: description, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(code)),
		CreatedAt: now, UpdatedAt: now,
	}

	var archive []byte

	if base != nil {
		sum := sha256.Sum256(base.Archive)
		module.BasePath, module.BaseSHA256, module.BaseSize = path.Clean(base.Path), hex.EncodeToString(sum[:]), int64(len(base.Archive))
		archive = base.Archive
	}

	if collections != nil {
		module.CollectionsKind, module.CollectionsPath = collections.Kind, path.Clean(collections.Path)
	}

	switch err := m.Store.SaveShellModule(ctx, module, code, archive, model.MaxShellModules); {
	case errors.Is(err, port.ErrConflict):
		return nil, refuseModule("Le catalogue contient déjà %d modules, le maximum.", model.MaxShellModules)
	case err != nil:
		return nil, errors.WithStack(err)
	}

	return module, nil
}

// Check tells whether a module can be installed, without installing it. A
// refusal is a *ShellModuleError.
func (m *ShellModules) Check(name, description string, code []byte) error {
	switch {
	case !model.ValidShellModuleName(name):
		return refuseModule("Le nom « %s » n'est pas valide : une lettre minuscule, puis des minuscules, des chiffres, « - » ou « _ », 32 caractères au plus.", name)
	case m.taken(name):
		return refuseModule("« %s » est déjà une commande du shell.", name)
	case utf8.RuneCountInString(description) > 200:
		return refuseModule("La description dépasse 200 caractères.")
	case len(code) > model.MaxShellModuleBytes:
		return refuseModule("Le module dépasse %d Mio.", model.MaxShellModuleBytes>>20)
	}

	if err := checkWASI(code); err != nil {
		return refuseModule("Ce fichier n'est pas un module utilisable : %s.", err)
	}

	return nil
}

// baseRoots are the directories a base may go under: those of the programs
// of a system. The workspace lives under /home, and the files of a base
// must not hide one of its files.
var baseRoots = []string{"/usr/", "/opt/"}

// CheckModuleBase tells whether a base can be installed: a directory under
// /usr or /opt, and a tar archive, gzipped or not, whose files fit the
// memory of the shell. nil is no base, which is fine. A refusal is a
// *ShellModuleError.
func CheckModuleBase(base *ModuleBase) error {
	if base == nil {
		return nil
	}

	if !baseDirectory(base.Path) {
		return refuseModule("La base doit aller dans un dossier sous /usr ou /opt, pas « %s ».", base.Path)
	}

	if len(base.Archive) > model.MaxShellModuleBytes {
		return refuseModule("L'archive de la base dépasse %d Mio.", model.MaxShellModuleBytes>>20)
	}

	if err := checkArchive(base.Archive); err != nil {
		return refuseModule("L'archive de la base n'est pas utilisable : %s.", err)
	}

	return nil
}

// baseDirectory tells whether a base may be unpacked below dir: an absolute
// directory under /usr or /opt, not one of them.
func baseDirectory(dir string) bool {
	clean := path.Clean(dir)

	return path.IsAbs(dir) && slices.ContainsFunc(baseRoots, func(root string) bool { return strings.HasPrefix(clean+"/", root) && clean+"/" != root })
}

// collectionKind is the form of the kind of a collection.
var collectionKind = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// CheckModuleCollections tells whether a module may read the collections
// it names: a kind written like a key, and a directory a base may go in.
// nil is no collection, which is fine. A refusal is a *ShellModuleError.
func CheckModuleCollections(collections *ModuleCollections) error {
	switch {
	case collections == nil:
		return nil
	case !collectionKind.MatchString(collections.Kind):
		return refuseModule("Le genre des collections « %s » n'est pas valide : des minuscules, des chiffres, « - » et « _ ».", collections.Kind)
	case !baseDirectory(collections.Path):
		return refuseModule("Les collections doivent aller dans un dossier sous /usr ou /opt, pas « %s ».", collections.Path)
	}

	return nil
}

// maxBaseEntries bounds the files and directories of a base.
const maxBaseEntries = 100_000

// checkArchive reads a tar archive, gzipped or not, as the shell will
// unpack it, and refuses what the shell would refuse when the page loads:
// a name that leaves the directory of the base, a link or a special file.
// It also refuses an archive whose files would not fit the memory of the
// shell, and a gzip stream that does not check out to its end.
func checkArchive(archive []byte) error {
	var (
		in io.Reader = bytes.NewReader(archive)
		gz *gzip.Reader
	)

	if bytes.HasPrefix(archive, []byte{0x1f, 0x8b}) {
		var err error
		if gz, err = gzip.NewReader(in); err != nil {
			return errors.New("le gzip est illisible")
		}

		gz.Multistream(false)
		in = gz
	}

	// Headers count with the content: an archive of empty entries is not
	// free to unpack.
	unpacked := &io.LimitedReader{R: in, N: model.MaxShellModuleBaseBytes + 1}
	reader := tar.NewReader(unpacked)
	tooLarge := errors.Errorf("ses fichiers dépassent %d Mio une fois décompressés", model.MaxShellModuleBaseBytes>>20)

	for entries := 0; ; entries++ {
		header, err := reader.Next()

		switch {
		case unpacked.N <= 0:
			return tooLarge
		case errors.Is(err, io.EOF) && entries == 0:
			return errors.New("l'archive est vide")
		case errors.Is(err, io.EOF):
			// The rest of the gzip stream holds its checksum.
			if gz != nil {
				if _, err := io.Copy(io.Discard, gz); err != nil {
					return errors.New("le gzip est tronqué ou corrompu")
				}
			}

			return nil
		case err != nil:
			return errors.New("ce n'est pas une archive tar lisible")
		case entries >= maxBaseEntries:
			return errors.Errorf("elle compte plus de %d entrées", maxBaseEntries)
		}

		name := strings.TrimPrefix(header.Name, "./")
		if strings.HasPrefix(name, "/") || slices.Contains(strings.Split(name, "/"), "..") {
			return errors.Errorf("« %s » sort du dossier de la base", header.Name)
		}

		switch header.Typeflag {
		case tar.TypeReg, tar.TypeDir, tar.TypeXGlobalHeader:
		default:
			return errors.Errorf("« %s » n'est ni un fichier ni un dossier : le shell refuse les liens", header.Name)
		}

		// Read the content too: a truncated archive fails here.
		if _, err := io.Copy(io.Discard, reader); err != nil {
			if unpacked.N <= 0 {
				return tooLarge
			}

			return errors.New("l'archive est tronquée")
		}
	}
}

// SetEnabled turns a module on or off for everyone.
func (m *ShellModules) SetEnabled(ctx context.Context, name string, enabled bool) error {
	return errors.WithStack(m.Store.SetShellModuleEnabled(ctx, name, enabled))
}

// Delete removes a module and its code.
func (m *ShellModules) Delete(ctx context.Context, name string) error {
	return errors.WithStack(m.Store.DeleteShellModule(ctx, name))
}

// Code returns the code or the archive of a base whose digest is sha256, for
// an enabled module.
func (m *ShellModules) Code(ctx context.Context, sha256 string) ([]byte, error) {
	_, code, err := m.Store.GetShellModuleCode(ctx, sha256)

	return code, errors.WithStack(err)
}

// Usable returns, among the modules of the catalogue, those the shell of a
// principal offers: enabled, allowed by the policy under their name, and not
// hidden by another command. reserved lists the commands of server tools,
// which keep their names.
func (m *ShellModules) Usable(modules []model.ShellModule, set policy.Set, restriction policy.Restriction, reserved []string) []model.ShellModule {
	allow, deny := set.ShellCommands(restriction)
	usable := make([]model.ShellModule, 0, len(modules))

	for _, module := range modules {
		switch {
		case !module.Enabled:
		// A version of the shell may bring a command of the name of a
		// module installed before it: the command of the shell wins.
		case m.taken(module.Name), slices.Contains(reserved, module.Name):
		case slices.Contains(deny, module.Name):
		case allow != nil && !slices.Contains(allow, module.Name):
		default:
			usable = append(usable, module)
		}
	}

	return usable
}

const wasiModule = "wasi_snapshot_preview1"

// dlModule names the functions hardness gives a module to load libraries
// with dlopen, as CPython loads numpy. They are the only imports besides
// WASI that its shell lets a module start with.
const dlModule = "hardness_dl"

var dlFunctions = []string{"needed", "load", "sym", "error"}

// checkWASI reads the structure of a WebAssembly binary and reports why the
// shell could not run it: it must import functions from WASI preview 1 and
// the loader of libraries of hardness only, and export its entry point
// _start. The
// browser validates the code itself; this only refuses early what would
// never start.
func checkWASI(code []byte) error {
	if len(code) < 8 || !bytes.Equal(code[:4], []byte("\x00asm")) {
		return errors.New("ce n'est pas un fichier WebAssembly")
	}

	if binary.LittleEndian.Uint32(code[4:8]) != 1 {
		return errors.New("c'est un composant ou une version de WebAssembly que le shell n'exécute pas")
	}

	r := &wasmReader{data: code[8:]}
	start := false

	for !r.done() {
		id := r.byte()
		section := r.sub(r.u32())

		if r.err != nil {
			return errors.New("le fichier est tronqué")
		}

		switch id {
		case 2:
			for n := section.u32(); n > 0 && section.err == nil; n-- {
				from, field := section.name(), section.name()
				if section.err == nil && from != wasiModule && (from != dlModule || !slices.Contains(dlFunctions, field)) {
					return errors.Errorf("il importe « %s.%s », hors de WASI preview 1 et du chargeur de bibliothèques de hardness", from, field)
				}

				if kind := section.importDesc(); section.err == nil && kind != 0 {
					return errors.Errorf("il importe « %s.%s » autrement que comme une fonction", from, field)
				}
			}
		case 7:
			for n := section.u32(); n > 0 && section.err == nil; n-- {
				name, kind := section.name(), section.byte()
				section.u32()

				if name == "_start" && kind == 0 {
					start = true
				}
			}
		}

		if section.err != nil {
			return errors.New("sa structure est illisible")
		}
	}

	if !start {
		return errors.New("il n'exporte pas de fonction _start : il faut un programme, pas une bibliothèque")
	}

	return nil
}

// wasmReader reads the fields of a WebAssembly binary. After a failure
// every read returns zero and err is set.
type wasmReader struct {
	data []byte
	err  error
}

func (r *wasmReader) done() bool { return r.err != nil || len(r.data) == 0 }

func (r *wasmReader) fail() { r.err, r.data = errors.New("malformed"), nil }

func (r *wasmReader) byte() byte {
	if len(r.data) == 0 {
		r.fail()

		return 0
	}

	b := r.data[0]
	r.data = r.data[1:]

	return b
}

// u32 reads an unsigned LEB128 integer of 32 bits.
func (r *wasmReader) u32() uint32 {
	var v uint64

	for shift := uint(0); shift < 35; shift += 7 {
		b := r.byte()
		v |= uint64(b&0x7f) << shift

		if b&0x80 == 0 {
			if v > 0xffffffff {
				r.fail()
			}

			return uint32(v)
		}
	}

	r.fail()

	return 0
}

func (r *wasmReader) sub(n uint32) *wasmReader {
	if r.err != nil || uint64(n) > uint64(len(r.data)) {
		r.fail()

		return &wasmReader{err: errors.New("malformed")}
	}

	sub := &wasmReader{data: r.data[:n]}
	r.data = r.data[n:]

	return sub
}

func (r *wasmReader) name() string {
	return string(r.sub(r.u32()).data)
}

// limits skips the limits of a table or of a memory.
func (r *wasmReader) limits() {
	flags := r.byte()
	if flags > 7 {
		r.fail()

		return
	}

	// Bit 2 marks 64-bit bounds: they are LEB128 integers either way, of
	// more bytes than u32 reads.
	if flags&4 != 0 {
		r.fail()

		return
	}

	r.u32()

	if flags&1 != 0 {
		r.u32()
	}
}

// importDesc reads the description of an import and returns its kind: 0 for
// a function.
func (r *wasmReader) importDesc() byte {
	kind := r.byte()

	switch kind {
	case 0: // function: its type
		r.u32()
	case 1: // table: element type, limits
		r.byte()
		r.limits()
	case 2: // memory
		r.limits()
	case 3: // global: value type, mutability
		r.byte()
		r.byte()
	default:
		r.fail()
	}

	return kind
}
