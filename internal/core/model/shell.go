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
)

// ShellModule is a WebAssembly program, built for WASI preview 1, that an
// administrator adds to the shell as a command. Its name is the name of the
// command: a policy allows or denies it in the shell commands family like
// any other, and the wildcard covers it, because an administrator chose it.
type ShellModule struct {
	Name        string `gorm:"primaryKey" json:"name"`
	Description string `json:"description"`
	// SHA256 is the digest of the code: the address the page fetches it at.
	SHA256    string    `json:"sha256"`
	Size      int64     `json:"size"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ShellModuleCode holds the code of a module, apart from its description so
// that listing the catalogue reads no code.
type ShellModuleCode struct {
	Name string `gorm:"primaryKey"`
	Data []byte
}

var shellModuleName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// ValidShellModuleName reports whether name can be the command of a module:
// a lowercase letter, then lowercase letters, digits, "-" or "_", 32
// characters at most. The stricter form than the shell asks keeps a name
// usable as a file name and in a policy.
func ValidShellModuleName(name string) bool {
	return shellModuleName.MatchString(name)
}
