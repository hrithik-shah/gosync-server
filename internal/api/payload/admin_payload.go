package payload

import (
	"encoding/json"
	"time"

	"gosync/internal/api/dto"
)

// AccountResponse is GET /account (PROTOCOL.md §18.1).
type AccountResponse struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Email      string    `json:"email"`
	Role       string    `json:"role"`
	QuotaBytes int64     `json:"quota_bytes"`
	UsedBytes  int64     `json:"used_bytes"`
	TwoFactor  bool      `json:"two_factor"`
	CreatedAt  time.Time `json:"created_at"`
}

func FromAccount(a dto.Account) AccountResponse {
	return AccountResponse{
		ID: a.ID.String(), Name: a.Name, Email: a.Email, Role: string(a.Role),
		QuotaBytes: a.QuotaBytes, UsedBytes: a.UsedBytes, TwoFactor: a.TwoFactor, CreatedAt: a.CreatedAt,
	}
}

// UpdateAccountRequest is PATCH /account: changes to the caller's own
// account that need their password (PROTOCOL.md §18.6).
type UpdateAccountRequest struct {
	TwoFactor *bool  `json:"two_factor" validate:"required"`
	Password  string `json:"password" validate:"required,max=72"`
}

// AdminUser is an account in the admin API (PROTOCOL.md §18.2).
type AdminUser struct {
	ID                  string     `json:"id"`
	Name                string     `json:"name"`
	Email               string     `json:"email"`
	Role                string     `json:"role"`
	QuotaBytes          *int64     `json:"quota_bytes"` // null: the server's
	EffectiveQuotaBytes int64      `json:"effective_quota_bytes"`
	UsedBytes           int64      `json:"used_bytes"`
	LibraryCount        int64      `json:"library_count"`
	Disabled            bool       `json:"disabled"`
	DisabledAt          *time.Time `json:"disabled_at"`
	EmailVerified       bool       `json:"email_verified"`
	PendingEmail        *string    `json:"pending_email"`
	TwoFactor           bool       `json:"two_factor"`
	CreatedAt           time.Time  `json:"created_at"`
}

type ListUsersResponse struct {
	Users []AdminUser `json:"users"`
	Total int64       `json:"total"`
}

// CreateUserRequest is POST /admin/users.
type CreateUserRequest struct {
	Email      string `json:"email" validate:"required,email,max=254"`
	Password   string `json:"password" validate:"required,min=8,max=72"`
	Name       string `json:"name" validate:"required,min=1,max=255"`
	Role       string `json:"role" validate:"omitempty,oneof=user admin"`
	QuotaBytes *int64 `json:"quota_bytes" validate:"omitnil,min=0"`
}

// UpdateUserRequest is PATCH /admin/users/{user_id}. Absent fields stay
// as they are.
type UpdateUserRequest struct {
	Name      *string `json:"name" validate:"omitnil,min=1,max=255"`
	Email     *string `json:"email" validate:"omitnil,email,max=254"`
	Password  *string `json:"password" validate:"omitnil,min=8,max=72"`
	Role      *string `json:"role" validate:"omitnil,oneof=user admin"`
	Disabled  *bool   `json:"disabled"`
	TwoFactor *bool   `json:"two_factor"`
	// QuotaBytes: a number sets the account's quota, null returns it to
	// the server's.
	QuotaBytes NullableInt64 `json:"quota_bytes"`
}

// NullableInt64 is a field that may be absent, null or a number.
type NullableInt64 struct {
	Set   bool   // present, even as null
	Value *int64 // nil for null
}

func (n *NullableInt64) UnmarshalJSON(b []byte) error {
	n.Set = true
	if string(b) == "null" {
		n.Value = nil
		return nil
	}
	var v int64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	n.Value = &v
	return nil
}

type DeleteUserResponse struct {
	DeletedLibraries     int64 `json:"deleted_libraries"`
	TransferredLibraries int64 `json:"transferred_libraries"`
}

// AdminLibrary is a library's metadata in the admin API: never its files.
type AdminLibrary struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Owner       *UserSummary `json:"owner"`
	MemberCount int64        `json:"member_count"`
	Size        int64        `json:"size"`
	FileCount   int64        `json:"file_count"`
	BytesUsed   int64        `json:"bytes_used"`
	QuotaBytes  int64        `json:"quota_bytes"`
	CreatedAt   time.Time    `json:"created_at"`
}

// AdminLibraryDetail is GET /admin/libraries/{library_id}.
type AdminLibraryDetail struct {
	AdminLibrary
	Members []Member `json:"members"`
}

type ListAdminLibrariesResponse struct {
	Libraries []AdminLibrary `json:"libraries"`
	Total     int64          `json:"total"`
}

func FromAdminUser(u dto.AdminUser) AdminUser {
	return AdminUser{
		ID: u.ID.String(), Name: u.Name, Email: u.Email, Role: string(u.Role),
		QuotaBytes: u.QuotaBytes, EffectiveQuotaBytes: u.EffectiveQuotaBytes, UsedBytes: u.UsedBytes,
		LibraryCount: u.LibraryCount, Disabled: u.DisabledAt != nil, DisabledAt: u.DisabledAt,
		EmailVerified: u.EmailVerified, PendingEmail: u.PendingEmail, TwoFactor: u.TwoFactor, CreatedAt: u.CreatedAt,
	}
}

func FromAdminUsers(us []dto.AdminUser) []AdminUser {
	out := make([]AdminUser, len(us))
	for i, u := range us {
		out[i] = FromAdminUser(u)
	}
	return out
}

func FromAdminLibrary(l dto.AdminLibrary) AdminLibrary {
	out := AdminLibrary{
		ID: l.ID.String(), Name: l.Name, MemberCount: l.MemberCount, Size: l.Size, FileCount: l.FileCount,
		BytesUsed: l.BytesUsed, QuotaBytes: l.QuotaBytes, CreatedAt: l.CreatedAt,
	}
	if l.Owner != nil {
		o := fromUser(*l.Owner)
		out.Owner = &o
	}
	return out
}

func FromAdminLibraries(ls []dto.AdminLibrary) []AdminLibrary {
	out := make([]AdminLibrary, len(ls))
	for i, l := range ls {
		out[i] = FromAdminLibrary(l)
	}
	return out
}

// Invitation is a pending invitation (PROTOCOL.md §18.4).
type Invitation struct {
	ID         string       `json:"id"`
	Email      string       `json:"email"`
	Role       string       `json:"role"`
	QuotaBytes *int64       `json:"quota_bytes"` // null: the server's
	InvitedBy  *UserSummary `json:"invited_by"`  // null once that admin is deleted
	SelfSignup bool         `json:"self_signup"` // asked for by email (§18.5)
	CreatedAt  time.Time    `json:"created_at"`
	ExpiresAt  time.Time    `json:"expires_at"`
}

// CreateInvitationRequest is POST /admin/invitations.
type CreateInvitationRequest struct {
	Email      string `json:"email" validate:"required,email,max=254"`
	Role       string `json:"role" validate:"omitempty,oneof=user admin"`
	QuotaBytes *int64 `json:"quota_bytes" validate:"omitnil,min=0"`
}

// CreateInvitationResponse carries the token, which is shown only here.
type CreateInvitationResponse struct {
	Invitation Invitation `json:"invitation"`
	Token      string     `json:"token"`
	Emailed    bool       `json:"emailed"`
}

type ListInvitationsResponse struct {
	Invitations []Invitation `json:"invitations"`
	Total       int64        `json:"total"`
}

func FromInvitation(i dto.Invitation) Invitation {
	out := Invitation{
		ID: i.ID.String(), Email: i.Email, Role: string(i.Role), QuotaBytes: i.QuotaBytes, SelfSignup: i.SelfSignup,
		CreatedAt: i.CreatedAt, ExpiresAt: i.ExpiresAt,
	}
	if i.InvitedBy != nil {
		by := fromUser(*i.InvitedBy)
		out.InvitedBy = &by
	}
	return out
}

func FromInvitations(is []dto.Invitation) []Invitation {
	out := make([]Invitation, len(is))
	for n, i := range is {
		out[n] = FromInvitation(i)
	}
	return out
}
