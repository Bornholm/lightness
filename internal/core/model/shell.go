package model

import (
	"regexp"
	"time"
)

// Limits of the catalogue of shell modules. The page downloads and compiles
// every module of the catalogue a user may run when it starts the shell.
const (
	MaxShellModuleBytes = 32 << 20
	MaxShellModules     = 20
	// MaxShellModuleBaseBytes bounds what the archive of a base holds once
	// unpacked: the base lives in the memory of the shell, capped at 512
	// MiB with everything else.
	MaxShellModuleBaseBytes = 128 << 20
)

// ShellModule is a WebAssembly program, built for WASI preview 1, that an
// administrator adds to the shell as a command. Its name is the name of the
// command: a policy allows or denies it in the shell commands family like
// any other, and the wildcard covers it, because an administrator chose it.
type ShellModule struct {
	Name        string `gorm:"primaryKey" json:"name"`
	Description string `json:"description"`
	// SHA256 is the digest of the code: the address the page fetches it at.
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// BasePath is the directory where the shell unpacks the base of the
	// module, the files it reads and cannot change, such as the standard
	// library of a language. Empty when the module has none. BaseSHA256
	// is the digest of the archive, BaseSize its size.
	BasePath   string    `json:"base_path,omitempty"`
	BaseSHA256 string    `json:"base_sha256,omitempty"`
	BaseSize   int64     `json:"base_size,omitempty"`
	// CollectionsKind names the kind of the collections of the definitions
	// directory the module reads, such as "amatl" for its configurations.
	// The shell mounts each one the user may read below CollectionsPath,
	// in a directory named after its key. Both are empty when the module
	// reads none.
	CollectionsKind string `json:"collections_kind,omitempty"`
	CollectionsPath string `json:"collections_path,omitempty"`
	Enabled    bool      `json:"enabled"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// ShellModuleCode holds the code of a module, apart from its description so
// that listing the catalogue reads no code.
type ShellModuleCode struct {
	Name string `gorm:"primaryKey"`
	Data []byte
	// Base is the archive of the base, a tar gzipped or not.
	Base []byte
}

var shellModuleName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// ValidShellModuleName reports whether name can be the command of a module:
// a lowercase letter, then lowercase letters, digits, "-" or "_", 32
// characters at most. The stricter form than the shell asks keeps a name
// usable as a file name and in a policy.
func ValidShellModuleName(name string) bool {
	return shellModuleName.MatchString(name)
}
