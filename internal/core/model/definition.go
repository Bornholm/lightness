package model

import "time"

// DefinitionKind names a family of definitions the definitions directory holds.
type DefinitionKind string

const (
	DefinitionTemplate DefinitionKind = "template"
	DefinitionSkill    DefinitionKind = "skill"
	DefinitionModule   DefinitionKind = "module"
	// DefinitionCollection is a tree of files the extensions read. Only
	// its entry is kept: the files are served from the directory.
	DefinitionCollection DefinitionKind = "collection"
	// DefinitionExtension is a Web extension. Like a module, it holds its
	// own state: pending, approved or disabled.
	DefinitionExtension DefinitionKind = "extension"
	// DefinitionCommand is a command of the conversation: a text sent to
	// the agent when the user types its name after "/".
	DefinitionCommand DefinitionKind = "command"
)

// Definition records one definition that came from the definitions directory:
// what was read last, and whether an administrator turned it on. A definition
// without an entry predates the definitions directory and stays as it was.
type Definition struct {
	Kind DefinitionKind `gorm:"primaryKey"`
	Key  string         `gorm:"primaryKey"`
	// Digest is the SHA-256 of the definition as it was last applied. A
	// synchronization publishes a new version only when it changes.
	Digest string `gorm:"not null"`
	// Enabled is false for a definition nobody turned on yet: a new one
	// arrives turned off.
	Enabled  bool
	SyncedAt time.Time
}

// DefinitionSync is the outcome of the last synchronization, kept for the
// administration.
type DefinitionSync struct {
	ID       int `gorm:"primaryKey"`
	At       time.Time
	OK       bool
	Problems []string `gorm:"serializer:json"`
	Added    []string `gorm:"serializer:json"`
	Updated  []string `gorm:"serializer:json"`
	Removed  []string `gorm:"serializer:json"`
}
