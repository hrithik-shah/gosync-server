package models

import (
	"time"

	"github.com/google/uuid"
)

// UserRole is an account's site-wide role (PROTOCOL.md §18). It is
// separate from a member's role in a library.
type UserRole string

const (
	UserRoleUser UserRole = "user"
	// UserRoleAdmin manages accounts and libraries, but gets no access to
	// what libraries hold.
	UserRoleAdmin UserRole = "admin"
)

type User struct {
	ID           uuid.UUID `gorm:"type:uuid;primaryKey"`
	Name         string
	Email        string // lowercased
	PasswordHash string
	Role         UserRole
	// QuotaBytes caps the storage of the libraries the user owns: nil uses
	// the server's USER_QUOTA, 0 is unlimited.
	QuotaBytes *int64
	// DisabledAt is when an admin disabled the account; nil if active.
	DisabledAt *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}
