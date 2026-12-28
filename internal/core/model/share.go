package model

import "time"

// ShareKind is what a public link shows. Its values are also the identifiers
// of the family of shares in the policies.
type ShareKind string

const (
	ShareConversation ShareKind = "conversation"
	ShareFile         ShareKind = "file"
)

// ShareKinds are the kinds of shares, in the order the pages list them.
var ShareKinds = []ShareKind{ShareConversation, ShareFile}

const (
	// MaxShareBytes bounds the copy one share keeps.
	MaxShareBytes = 16 << 20
	// MaxUserShares and MaxUserShareBytes bound what the shares in force of
	// one user hold together: the copies are kept in the database.
	MaxUserShares     = 50
	MaxUserShareBytes = 100 << 20
	// DefaultShareDays is what the form proposes, within the limit of the
	// policies.
	DefaultShareDays = 7
)

// Share is a copy of a conversation or of a file, that whoever holds its
// address reads without an account until it expires.
type Share struct {
	ID string `gorm:"primaryKey"`
	// Token is the address, 256 random bits. It is kept as it is, so that its
	// owner finds the link again: the copy it opens is in the same database.
	Token       string `gorm:"uniqueIndex;not null"`
	OwnerID     string `gorm:"index;not null"`
	WorkspaceID string `gorm:"index;not null"`
	Kind        ShareKind
	// Title is shown to the public: a title the owner chose, or the name of the
	// file without its folder.
	Title string
	Size  int64
	// Objects are the objects of the plugins whose content the conversation
	// held. One that gets kept to some models later closes the link.
	Objects   []string `gorm:"serializer:json"`
	CreatedAt time.Time
	ExpiresAt time.Time `gorm:"index"`
}

// ShareContent is the copy, apart from the share so that a list never reads it:
// the bytes of a file, or the JSON of the messages.
type ShareContent struct {
	ShareID string `gorm:"primaryKey"`
	Data    []byte
}

// SharedMessage is one message of a shared conversation.
type SharedMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}
