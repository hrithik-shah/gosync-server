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
	// EmailVerifiedAt is when Email was confirmed (PROTOCOL.md §18.5); nil
	// for an account that signed up while the server had no email, which
	// confirms its address at its next sign-in once it has.
	EmailVerifiedAt *time.Time
	// TwoFactor asks for an emailed code at every sign-in (§18.6), as
	// REQUIRE_TWO_FACTOR does for every account.
	TwoFactor bool
	CreatedAt time.Time
	UpdatedAt time.Time
}
