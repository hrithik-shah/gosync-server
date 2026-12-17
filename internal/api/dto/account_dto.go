package dto

import (
	"time"

	"github.com/google/uuid"

	"gosync/internal/models"
)

// Account is the signed-in user's own account (PROTOCOL.md §18.1).
type Account struct {
	ID         uuid.UUID
	Name       string
	Email      string
	Role       models.UserRole
	QuotaBytes int64 // effective: the account's own or the server's; 0 = unlimited
	UsedBytes  int64 // total bytes_used of the libraries it is the owner of record of
	TwoFactor  bool  // the account's own choice of sign-in codes (§18.6)
	CreatedAt  time.Time
}

// AdminUser is an account as admins see it (PROTOCOL.md §18.2).
type AdminUser struct {
	ID    uuid.UUID
	Name  string
	Email string
	Role  models.UserRole
	// QuotaBytes is the account's own quota; nil uses the server's.
	QuotaBytes          *int64
	EffectiveQuotaBytes int64 // 0 = unlimited
	UsedBytes           int64
	LibraryCount        int64 // libraries the user is a member of
	DisabledAt          *time.Time
	// EmailVerified: the address is confirmed (§18.5). PendingEmail is a
	// new one an admin gave the account, waiting to be confirmed.
	EmailVerified bool
	PendingEmail  *string
	TwoFactor     bool
	CreatedAt     time.Time
}

// NewUser is an account an admin creates.
type NewUser struct {
	RegisterInput
	Role       models.UserRole
	QuotaBytes *int64 // nil uses the server's quota
}

// UserPatch changes an account; nil fields stay as they are.
type UserPatch struct {
	Name     *string
	Email    *string
	Password *string
	Role     *models.UserRole
	Disabled *bool
	// TwoFactor turns the account's sign-in codes on or off (§18.6).
	TwoFactor *bool
	// SetQuota changes the quota to QuotaBytes, where nil means the
	// server's.
	SetQuota   bool
	QuotaBytes *int64
}

// UserDeletion is what deleting an account did to its libraries.
type UserDeletion struct {
	// DeletedLibraries had no other member.
	DeletedLibraries int64
	// TransferredLibraries lost their only owner, so another member
	// became one.
	TransferredLibraries int64
}

// AdminLibrary is a library's metadata as admins see it: never its files.
type AdminLibrary struct {
	ID          uuid.UUID
	Name        string
	Owner       *UserSummary // the owner of record; nil only while being deleted
	MemberCount int64
	Size        int64
	FileCount   int64
	BytesUsed   int64
	QuotaBytes  int64 // the library's own limit; 0 = unlimited
	CreatedAt   time.Time
	Members     []Member // only from AdminLibrary, not lists
}

// Page selects part of a list: Query filters it, case-insensitively.
type Page struct {
	Query  string
	Limit  int
	Offset int
}

// NewInvitation is what an admin fills in to invite someone (PROTOCOL.md
// §18.4). The account they make gets this role and quota.
type NewInvitation struct {
	Email      string
	Role       models.UserRole // empty: user
	QuotaBytes *int64          // nil: the server's default
}

// Invitation is a pending invitation. Its token is shown only once, when
// it's made.
type Invitation struct {
	ID         uuid.UUID
	Email      string
	Role       models.UserRole
	QuotaBytes *int64
	InvitedBy  *UserSummary // nil once that admin's account is deleted
	// SelfSignup: the person asked for it by email (PROTOCOL.md §18.5).
	SelfSignup bool
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

// InvitationLink is a new invitation with its token.
type InvitationLink struct {
	Invitation Invitation
	Token      string
	// Emailed reports whether the invitation was emailed (§18.5).
	Emailed bool
}
