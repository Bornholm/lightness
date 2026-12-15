package guardfs_test

import (
	"io"
	"os"
	"testing"

	"github.com/bornholm/hardness/vfs"
	"github.com/bornholm/lightness/internal/guardfs"
	"github.com/bornholm/lightness/internal/war"
)

// A restore swaps the tree at once: the new files are there, what the agent
// had read is forgotten, and only the application may do it.
func TestReplaceWith(t *testing.T) {
	guard := guardfs.New(vfs.NewMemory(vfs.MemoryOptions{}))

	guard.SetActor(war.Human)

	if err := vfs.WriteFile(guard, "/old.md", []byte("v1"), 0o644); err != nil {
		t.Fatalf("%+v", err)
	}

	guard.SetActor(war.Agent)

	f, err := guard.OpenFile("/old.md", os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := io.ReadAll(f); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := f.Close(); err != nil {
		t.Fatalf("%+v", err)
	}

	guard.EndRequest()

	if len(guard.Reads()) != 1 {
		t.Fatalf("the read was not recorded: %v", guard.Reads())
	}

	staged := guard.Sibling()
	if err := vfs.WriteFile(staged, "/new.md", []byte("v2"), 0o644); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := guard.ReplaceWith(staged); err == nil {
		t.Fatalf("the agent replaced the files")
	}

	guard.SetActor(war.System)

	if err := guard.ReplaceWith(staged); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := guard.Stat("/old.md"); err == nil {
		t.Errorf("the old file is still there")
	}

	if got, err := vfs.ReadFile(guard, "/new.md"); err != nil || string(got) != "v2" {
		t.Errorf("the new file holds %q, %v", got, err)
	}

	if reads := guard.Reads(); len(reads) != 0 {
		t.Errorf("the reads survived the replacement: %v", reads)
	}

	if taken := guard.TakeMutations(); len(taken) != 1 {
		t.Errorf("the mutation of the human was lost or a restore was reported: %v", taken)
	}
}

// A file opened for reading and writing, as a WebAssembly module built by Go
// opens every file, can be read by an agent that never read it. Its first
// write is where the change starts, and where it is refused.
func TestReadWriteHandleIsCheckedAtItsFirstWrite(t *testing.T) {
	guard := guardfs.New(vfs.NewMemory(vfs.MemoryOptions{}))

	guard.SetActor(war.Human)

	if err := vfs.WriteFile(guard, "/rapport.md", []byte("version humaine"), 0o644); err != nil {
		t.Fatalf("%+v", err)
	}

	guard.EndRequest()
	guard.TakeMutations()
	guard.SetActor(war.Agent)

	if _, err := guard.OpenFile("/rapport.md", os.O_RDWR|os.O_TRUNC, 0o644); err == nil {
		t.Fatalf("a truncating open of a file never read was allowed")
	}

	f, err := guard.OpenFile("/rapport.md", os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open for reading and writing: %+v", err)
	}

	if _, err := f.Write([]byte("écrasé")); err == nil {
		t.Fatalf("a write to a file never read was allowed")
	}

	if _, err := f.(io.WriterAt).WriteAt([]byte("écrasé"), 0); err == nil {
		t.Fatalf("a write at an offset to a file never read was allowed")
	}

	if err := f.(interface{ Truncate(int64) error }).Truncate(0); err == nil {
		t.Fatalf("a truncation of a file never read was allowed")
	}

	content, err := io.ReadAll(f)
	if err != nil || string(content) != "version humaine" {
		t.Fatalf("read through the handle: %q, %v", content, err)
	}

	if err := f.Close(); err != nil {
		t.Fatalf("%+v", err)
	}

	if mutations := guard.TakeMutations(); len(mutations) != 0 {
		t.Fatalf("a handle that wrote nothing reported a change: %v", mutations)
	}

	// The read to the end counts once the request is over. The same handle
	// then writes.
	guard.EndRequest()
	guard.SetActor(war.Agent)

	f, err = guard.OpenFile("/rapport.md", os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := f.Write([]byte("VERSION")); err != nil {
		t.Fatalf("a write after a read was refused: %+v", err)
	}

	if err := f.Close(); err != nil {
		t.Fatalf("%+v", err)
	}

	mutation, changed := guard.TakeMutations()["/rapport.md"]
	if !changed || mutation.Origin != war.Agent || mutation.ReadVersion == "" {
		t.Fatalf("the change was not reported with the version it was made against: %+v", mutation)
	}

	if content, _ := vfs.ReadFile(guard, "/rapport.md"); string(content) != "VERSION humaine" {
		t.Fatalf("unexpected content: %q", content)
	}
}

// A file opened for reading cannot be changed through the methods a
// WebAssembly module writes with.
func TestReadOnlyHandleCannotChangeItsFile(t *testing.T) {
	guard := guardfs.New(vfs.NewMemory(vfs.MemoryOptions{}))

	guard.SetActor(war.Human)

	if err := vfs.WriteFile(guard, "/rapport.md", []byte("version humaine"), 0o644); err != nil {
		t.Fatalf("%+v", err)
	}

	guard.EndRequest()
	guard.TakeMutations()
	guard.SetActor(war.Agent)

	f, err := guard.OpenFile("/rapport.md", os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := f.Write([]byte("x")); err == nil {
		t.Errorf("Write through a read-only handle was allowed")
	}

	if _, err := f.(io.WriterAt).WriteAt([]byte("x"), 0); err == nil {
		t.Errorf("WriteAt through a read-only handle was allowed")
	}

	if err := f.(interface{ Truncate(int64) error }).Truncate(0); err == nil {
		t.Errorf("Truncate through a read-only handle was allowed")
	}

	_ = f.Close()

	if content, _ := vfs.ReadFile(guard, "/rapport.md"); string(content) != "version humaine" {
		t.Errorf("the file changed: %q", content)
	}

	if mutations := guard.TakeMutations(); len(mutations) != 0 {
		t.Errorf("a change was reported: %v", mutations)
	}
}

// An extension replaces what it wrote itself while nobody changed it; once
// someone did, it is held to what the agent read again.
func TestPluginReplacesItsOwnOutput(t *testing.T) {
	guard := guardfs.New(vfs.NewMemory(vfs.MemoryOptions{}))

	guard.SetActor(war.Human)

	if err := vfs.WriteFile(guard, "/notes.md", []byte("à moi"), 0o644); err != nil {
		t.Fatalf("%+v", err)
	}

	guard.EndRequest()
	guard.SetActor(war.Plugin)

	if err := vfs.WriteFile(guard, "/notes.md", []byte("remplacé"), 0o644); err == nil {
		t.Fatalf("an extension replaced a file of the user nobody read")
	}

	if err := guard.Mkdir("/.design", 0o755); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := vfs.WriteFile(guard, "/.design/BRIEF.md", []byte("v1"), 0o644); err != nil {
		t.Fatalf("%+v", err)
	}

	guard.EndRequest()
	guard.SetActor(war.Plugin)

	if err := vfs.WriteFile(guard, "/.design/BRIEF.md", []byte("v2"), 0o644); err != nil {
		t.Fatalf("an extension could not replace its own output: %+v", err)
	}

	// Written aside then moved in place, the file is still its own.
	if err := vfs.WriteFile(guard, "/.design/tmp", []byte("v2b"), 0o644); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := guard.Rename("/.design/tmp", "/.design/OUT.md"); err != nil {
		t.Fatalf("%+v", err)
	}

	guard.EndRequest()
	guard.SetActor(war.Plugin)

	if err := vfs.WriteFile(guard, "/.design/OUT.md", []byte("v2c"), 0o644); err != nil {
		t.Fatalf("an extension could not replace the file it renamed: %+v", err)
	}

	guard.EndRequest()
	guard.SetActor(war.Human)

	if err := vfs.WriteFile(guard, "/.design/BRIEF.md", []byte("retouché"), 0o644); err != nil {
		t.Fatalf("%+v", err)
	}

	guard.EndRequest()
	guard.SetActor(war.Plugin)

	if err := vfs.WriteFile(guard, "/.design/BRIEF.md", []byte("v3"), 0o644); err == nil {
		t.Fatalf("an extension replaced its output after the user changed it")
	}

	guard.SetActor(war.Agent)

	if err := vfs.WriteFile(guard, "/.design/BRIEF.md", []byte("agent"), 0o644); err == nil {
		t.Fatalf("the agent replaced an output of an extension it never read")
	}
}
