package models

import (
	"time"

	"github.com/google/uuid"
)

// Library is the unit of sync: it owns one root directory, one event
// sequence and one Merkle root.
type Library struct {
	ID             uuid.UUID `gorm:"type:uuid;primaryKey"`
	Name           string
	EventSeq       int64 // last seq handed out (the library's head_seq)
	MinRetainedSeq int64 // oldest seq still stored
	BytesUsed      int64 // total size of the distinct content in library_blobs
	CreatedAt      time.Time
}

// Role is a user's access level in a library.
type Role string

const (
	RoleReader Role = "reader"
	RoleWriter Role = "writer"
	RoleOwner  Role = "owner"
)

func (r Role) rank() int {
	switch r {
	case RoleReader:
		return 1
	case RoleWriter:
		return 2
	case RoleOwner:
		return 3
	default:
		return 0
	}
}

// AtLeast reports whether r grants at least the access of min. Unknown
// roles grant nothing.
func (r Role) AtLeast(min Role) bool {
	return r.rank() > 0 && r.rank() >= min.rank()
}

type LibraryMember struct {
	LibraryID uuid.UUID `gorm:"type:uuid;primaryKey"`
	UserID    uuid.UUID `gorm:"type:uuid;primaryKey"`
	Role      Role
	CreatedAt time.Time
}
