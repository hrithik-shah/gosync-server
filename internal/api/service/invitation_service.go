package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/models"
)

// InvitationService makes and lists invitations (PROTOCOL.md §18.4).
// Admins use it through the API, and gosync-admin to invite the first
// admin. Accepting one is signing up with its token (AuthService.Register).
type InvitationService struct {
	db    *gorm.DB
	ttl   time.Duration
	email *Email // nil: invitations aren't emailed
	now   func() time.Time
}

// NewInvitationService makes invitations valid for ttl. With email, they
// are also emailed (PROTOCOL.md §18.5).
func NewInvitationService(db *gorm.DB, ttl time.Duration, email *Email) *InvitationService {
	return &InvitationService{db: db, ttl: ttl, email: email, now: func() time.Time { return time.Now().UTC() }}
}

const invitationQuery = `
SELECT i.id, i.email, i.role, i.quota_bytes, i.self_signup, i.created_at, i.expires_at,
       u.id AS inviter_id, u.name AS inviter_name, u.email AS inviter_email
FROM invitations i LEFT JOIN users u ON u.id = i.invited_by`

type invitationRow struct {
	ID           uuid.UUID
	Email        string
	Role         models.UserRole
	QuotaBytes   *int64
	SelfSignup   bool
	CreatedAt    time.Time
	ExpiresAt    time.Time
	InviterID    *uuid.UUID
	InviterName  *string
	InviterEmail *string
}

func (r invitationRow) dto() dto.Invitation {
	out := dto.Invitation{
		ID: r.ID, Email: r.Email, Role: r.Role, QuotaBytes: r.QuotaBytes, SelfSignup: r.SelfSignup,
		CreatedAt: r.CreatedAt.UTC(), ExpiresAt: r.ExpiresAt.UTC(),
	}
	if r.InviterID != nil {
		out.InvitedBy = &dto.UserSummary{ID: *r.InviterID, Name: deref(r.InviterName), Email: deref(r.InviterEmail)}
	}
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Create invites email, replacing any pending invitation for it, whose
// link then stops working. by is the inviting admin; nil for gosync-admin.
// Where the server has email, the invitation is emailed too; if that
// fails, it's still made, with Emailed false, for the admin to pass on.
func (s *InvitationService) Create(ctx context.Context, by *uuid.UUID, in dto.NewInvitation) (dto.InvitationLink, error) {
	email := normalizeEmail(in.Email)
	role := in.Role
	if role == "" {
		role = models.UserRoleUser
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return dto.InvitationLink{}, apperror.Internal("failed to make an invitation token", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := s.now()

	var row struct{ ID uuid.UUID }
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var taken bool
		if err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM users WHERE email = ?)`, email).Scan(&taken).Error; err != nil {
			return err
		}
		if taken {
			return apperror.EmailTaken()
		}
		return tx.Raw(`
			INSERT INTO invitations (id, email, token_hash, role, quota_bytes, invited_by, created_at, expires_at)
			VALUES (@id, @email, @hash, @role, @quota, @by, @now, @expires)
			ON CONFLICT (email) DO UPDATE SET
				token_hash = EXCLUDED.token_hash, role = EXCLUDED.role, quota_bytes = EXCLUDED.quota_bytes,
				invited_by = EXCLUDED.invited_by, created_at = EXCLUDED.created_at, expires_at = EXCLUDED.expires_at,
				self_signup = false
			RETURNING id`,
			map[string]any{
				"id": uuid.New(), "email": email, "hash": hashToken(token), "role": string(role),
				"quota": in.QuotaBytes, "by": by, "now": now, "expires": now.Add(s.ttl),
			}).Scan(&row).Error
	})
	if err != nil {
		return dto.InvitationLink{}, wrapInternal(err, "failed to create invitation")
	}
	inv, err := s.get(s.db.WithContext(ctx), row.ID)
	if err != nil {
		return dto.InvitationLink{}, err
	}
	out := dto.InvitationLink{Invitation: inv, Token: token}
	if s.email.Enabled() {
		inviter := ""
		if inv.InvitedBy != nil {
			inviter = inv.InvitedBy.Name
		}
		if err := s.email.SendInvitation(ctx, email, inviter, token, s.ttl); err != nil {
			slog.WarnContext(ctx, "couldn't email an invitation; the admin has its link", "err", err)
		} else {
			out.Emailed = true
		}
	}
	return out, nil
}

// upsertSelfSignUp makes the invitation someone asked for by email
// (PROTOCOL.md §18.5). If an admin had already invited the address, that
// invitation stays, with its role and quota, and gets the new token: the
// emailed link works and the admin's stops. Expired sign-ups are deleted.
func upsertSelfSignUp(tx *gorm.DB, email, tokenHash string, now, expires time.Time) error {
	if err := tx.Exec(`DELETE FROM invitations WHERE self_signup AND expires_at < ?`, now).Error; err != nil {
		return err
	}
	return tx.Exec(`
		INSERT INTO invitations (id, email, token_hash, role, self_signup, created_at, expires_at)
		VALUES (@id, @email, @hash, 'user', true, @now, @expires)
		ON CONFLICT (email) DO UPDATE SET
			token_hash = EXCLUDED.token_hash,
			expires_at = GREATEST(invitations.expires_at, EXCLUDED.expires_at)`,
		map[string]any{"id": uuid.New(), "email": email, "hash": tokenHash, "now": now, "expires": expires}).Error
}

func (s *InvitationService) get(db *gorm.DB, id uuid.UUID) (dto.Invitation, error) {
	var rows []invitationRow
	if err := db.Raw(invitationQuery+` WHERE i.id = ?`, id).Scan(&rows).Error; err != nil {
		return dto.Invitation{}, apperror.Internal("failed to load invitation", err)
	}
	if len(rows) == 0 {
		return dto.Invitation{}, apperror.NotFound("invitation not found")
	}
	return rows[0].dto(), nil
}

// List lists pending invitations, newest first, expired ones included,
// with the total that match.
func (s *InvitationService) List(ctx context.Context, p dto.Page) ([]dto.Invitation, int64, error) {
	q := strings.TrimSpace(p.Query)
	args := map[string]any{"q": q, "pat": likePattern(q), "limit": p.Limit, "offset": p.Offset}
	const filter = ` WHERE (@q = '' OR i.email ILIKE @pat)`
	db := s.db.WithContext(ctx)
	var total int64
	if err := db.Raw(`SELECT count(*) FROM invitations i`+filter, args).Scan(&total).Error; err != nil {
		return nil, 0, apperror.Internal("failed to count invitations", err)
	}
	var rows []invitationRow
	if err := db.Raw(invitationQuery+filter+` ORDER BY i.created_at DESC, i.id LIMIT @limit OFFSET @offset`, args).
		Scan(&rows).Error; err != nil {
		return nil, 0, apperror.Internal("failed to list invitations", err)
	}
	out := make([]dto.Invitation, len(rows))
	for i, r := range rows {
		out[i] = r.dto()
	}
	return out, total, nil
}

// Delete withdraws an invitation: its link stops working.
func (s *InvitationService) Delete(ctx context.Context, id uuid.UUID) error {
	res := s.db.WithContext(ctx).Exec(`DELETE FROM invitations WHERE id = ?`, id)
	if res.Error != nil {
		return apperror.Internal("failed to delete invitation", res.Error)
	}
	if res.RowsAffected == 0 {
		return apperror.NotFound("invitation not found")
	}
	return nil
}

// Lookup returns the email a valid invitation is for and when it expires,
// for the page that accepts it.
func (s *InvitationService) Lookup(ctx context.Context, token string) (email string, expires time.Time, err error) {
	var rows []struct {
		Email     string
		ExpiresAt time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT email, expires_at FROM invitations WHERE token_hash = ?`, hashToken(token)).
		Scan(&rows).Error; err != nil {
		return "", time.Time{}, apperror.Internal("failed to look up invitation", err)
	}
	if len(rows) == 0 || !s.now().Before(rows[0].ExpiresAt) {
		return "", time.Time{}, apperror.InvalidInvitation()
	}
	return rows[0].Email, rows[0].ExpiresAt.UTC(), nil
}

// acceptedInvitation is what an invitation gives the account made with it.
type acceptedInvitation struct {
	ID         uuid.UUID
	Email      string
	Role       models.UserRole
	QuotaBytes *int64
	ExpiresAt  time.Time
}

// takeInvitation locks the valid invitation with token, inside the
// transaction that makes the account and then deletes it, so two sign-ups
// can't both use it.
func takeInvitation(tx *gorm.DB, token string, now time.Time) (acceptedInvitation, error) {
	var rows []acceptedInvitation
	if err := tx.Raw(`SELECT id, email, role, quota_bytes, expires_at FROM invitations WHERE token_hash = ? FOR UPDATE`,
		hashToken(token)).Scan(&rows).Error; err != nil {
		return acceptedInvitation{}, err
	}
	if len(rows) == 0 || !now.Before(rows[0].ExpiresAt) {
		return acceptedInvitation{}, apperror.InvalidInvitation()
	}
	return rows[0], nil
}
