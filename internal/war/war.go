// Package war holds the write-after-read rule: an agent may change an
// existing file only after reading the version it is about to replace.
//
// The package is plain Go with no dependency beyond the standard library, so
// the same rule compiles into the WebAssembly module of the browser and runs
// in the tests of the server.
package war

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
)

// VersionOf returns the version of a file content: its SHA-256, in hex. Two
// files with the same bytes have the same version, whatever their dates.
func VersionOf(data []byte) string {
	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:])
}

// Actor is who performs an operation on the files.
type Actor string

const (
	// Human is the user, through the terminal, the editor or an upload.
	Human Actor = "human"
	// Agent is the model, through its tools.
	Agent Actor = "agent"
	// Plugin is the output of a server tool written into the workspace.
	Plugin Actor = "plugin"
	// System is the application itself, loading or restoring files.
	System Actor = "system"
	// Sync is a change made in the folder of the workspace, on its
	// location, that a synchronisation brought back.
	Sync Actor = "sync"
)

// ParseActor reads an actor name. Anything unknown is the agent: the
// strictest actor is the safe reading of a request that does not say.
func ParseActor(name string) Actor {
	switch Actor(name) {
	case Human, Plugin, System, Sync:
		return Actor(name)
	default:
		return Agent
	}
}

// NeedsRead tells whether the actor must have read a file to change it. A
// plugin output is held to what the agent read: the agent asked for it.
func (a Actor) NeedsRead() bool {
	return a == Agent || a == Plugin
}

// Records tells whether what the actor reads or writes counts as known by
// the agent. Only the agent's own reads and writes do.
func (a Actor) Records() bool {
	return a == Agent
}

var (
	// ErrNotRead refuses a change to a file the agent never read.
	ErrNotRead error = &refusal{"this file has not been read: read it before changing it"}
	// ErrStale refuses a change to a file that changed after the agent
	// read it.
	ErrStale error = &refusal{"this file changed since it was read: read it again before changing it"}
)

// refusal is an error of the rule. It is a permission error too: a
// WebAssembly module sees it as EACCES, "permission denied", where an error
// of no known kind would reach it as an I/O error. errors.Is with
// fs.ErrPermission thus also holds for a refusal of the rule: compare with
// ErrNotRead and ErrStale to tell it from a lack of rights.
type refusal struct{ message string }

func (r *refusal) Error() string { return r.message }

func (r *refusal) Is(target error) bool { return target == fs.ErrPermission }

// Reads remembers which version of each file the agent knows. It is plain
// data: it is saved with the workspace state and does not depend on what the
// conversation still holds.
//
// It is not safe for concurrent use; its owner serializes access.
type Reads struct {
	versions map[string]string
}

// NewReads returns an empty record.
func NewReads() *Reads {
	return &Reads{versions: map[string]string{}}
}

// Record notes that the agent knows this version of path.
func (r *Reads) Record(path, version string) {
	r.versions[path] = version
}

// Version returns the version of path the agent knows, or "".
func (r *Reads) Version(path string) string {
	return r.versions[path]
}

// Check tells whether the agent may change path, whose current version is
// given.
func (r *Reads) Check(path, current string) error {
	known, ok := r.versions[path]

	switch {
	case !ok:
		return ErrNotRead
	case known != current:
		return ErrStale
	default:
		return nil
	}
}

// Forget drops what is known of path.
func (r *Reads) Forget(path string) {
	delete(r.versions, path)
}

// Export returns a copy of the record.
func (r *Reads) Export() map[string]string {
	out := make(map[string]string, len(r.versions))
	for path, version := range r.versions {
		out[path] = version
	}

	return out
}

// Load replaces the record.
func (r *Reads) Load(versions map[string]string) {
	r.versions = make(map[string]string, len(versions))
	for path, version := range versions {
		r.versions[path] = version
	}
}
