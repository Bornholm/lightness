package model

import "time"

// ReadLocation is a tree of files lightness reads and never writes: what the
// background job of a plugin may look at. It is not a StorageLocation, whose
// root is often a directory kept for lightness.
type ReadLocation struct {
	ID   string `gorm:"primaryKey"`
	Name string `gorm:"not null"`
	// Kind is a connector name, as in StorageLocation.
	Kind string `gorm:"not null"`
	// Config holds the settings that are not secret and the references to
	// the secrets. Never a secret.
	Config    map[string]string `gorm:"serializer:json"`
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
}
