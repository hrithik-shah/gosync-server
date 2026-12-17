package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/repository"
	"gosync/internal/api/utils/jwtutil"
	"gosync/internal/config"
	"gosync/internal/database"
	"gosync/internal/merkle"
	"gosync/internal/models"
)

// bcrypt ignores input past 72 bytes, so longer passwords are rejected
// rather than silently truncated.
const maxPasswordBytes = 72

type AuthConfig struct {
	JWTSecret  string
	AccessTTL  time.Duration
	RefreshTTL time.Duration
	// BcryptCost defaults to bcrypt.DefaultCost. Tests lower it.
	BcryptCost int
	// OpenRegistration lets anyone sign up; otherwise signing up needs an
	// invitation (PROTOCOL.md §18.4).
	OpenRegistration bool
	// Email sends the server's emails; nil if it has none (§18.5).
	Email *Email
	// RequireTwoFactor asks every account for an emailed code at sign-in
	// (§18.6). It needs Email.
	RequireTwoFactor bool
}

type AuthService struct {
	db  *gorm.DB
	q   *repository.Query
	cfg AuthConfig
	now func() time.Time

	dummyHashOnce sync.Once
	dummyHash     []byte
}

func NewAuthService(db *gorm.DB, cfg AuthConfig) *AuthService {
	if cfg.BcryptCost == 0 {
		cfg.BcryptCost = bcrypt.DefaultCost
	}
	return &AuthService{db: db, q: repository.Use(db), cfg: cfg, now: func() time.Time { return time.Now().UTC() }}
}

// OpenRegistration reports whether anyone may sign up.
func (s *AuthService) OpenRegistration() bool { return s.cfg.OpenRegistration }

// SetOpenRegistration changes it; tests use it before serving.
func (s *AuthService) SetOpenRegistration(open bool) { s.cfg.OpenRegistration = open }

// Email is the server's email; nil if it has none.
func (s *AuthService) Email() *Email { return s.cfg.Email }

// SetEmail changes it, and SetRequireTwoFactor whether every account
// needs sign-in codes; tests use them before serving.
func (s *AuthService) SetEmail(e *Email)           { s.cfg.Email = e }
func (s *AuthService) SetRequireTwoFactor(on bool) { s.cfg.RequireTwoFactor = on }

// RequireTwoFactor reports whether every account needs a sign-in code.
// Without email, none does (§18.6).
func (s *AuthService) RequireTwoFactor() bool { return s.cfg.RequireTwoFactor && s.cfg.Email.Enabled() }

// Register creates a user together with their default library: the
// library, the owner membership and the empty root directory, in one
// transaction. With an invitation, the account gets the invitation's role
// and quota and the invitation is used up; without one, signing up needs
// OpenRegistration (PROTOCOL.md §18.4), and a server with email sends a
// link instead (SignUp, §18.5).
func (s *AuthService) Register(ctx context.Context, in dto.RegisterInput) (dto.Registration, error) {
	if in.Invitation == "" {
		if !s.cfg.OpenRegistration {
			return dto.Registration{}, apperror.RegistrationClosed()
		}
		if s.cfg.Email.Enabled() {
			return dto.Registration{}, apperror.EmailLinkRequired()
		}
	}
	return s.createAccount(ctx, in, models.UserRoleUser, nil, false)
}

// hashPassword hashes a new password.
func (s *AuthService) hashPassword(password string) (string, error) {
	if len(password) > maxPasswordBytes {
		return "", apperror.BadRequest("password must be at most 72 bytes").
			WithDetail("field", "password").WithDetail("rule", "max_bytes")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), s.cfg.BcryptCost)
	if err != nil {
		return "", apperror.Internal("failed to hash password", err)
	}
	return string(hash), nil
}

// createAccount creates a user with their default library. Registering
// and admins creating accounts (PROTOCOL.md §18.2) both use it. With
// in.Invitation, the invitation's role and quota replace role and quota.
// The address counts as confirmed when an admin made the account or it
// came from an invitation, whose link went to it (§18.5).
func (s *AuthService) createAccount(ctx context.Context, in dto.RegisterInput, role models.UserRole, quota *int64, byAdmin bool) (dto.Registration, error) {
	hash, err := s.hashPassword(in.Password)
	if err != nil {
		return dto.Registration{}, err
	}

	user := &models.User{
		ID:           uuid.New(),
		Name:         strings.TrimSpace(in.Name),
		Email:        normalizeEmail(in.Email),
		PasswordHash: hash,
		Role:         role,
		QuotaBytes:   quota,
	}
	if byAdmin || in.Invitation != "" {
		now := s.now()
		user.EmailVerifiedAt = &now
	}
	library := &models.Library{ID: uuid.New(), Name: config.DefaultLibraryName, EventSeq: 0, MinRetainedSeq: 1}

	err = s.db.WithContext(ctx).Transaction(func(gtx *gorm.DB) error {
		tx := repository.Use(gtx)
		if in.Invitation != "" {
			inv, err := takeInvitation(gtx, in.Invitation, s.now())
			if err != nil {
				return err
			}
			if inv.Email != user.Email {
				return apperror.BadRequest("the email must be the one the invitation is for").
					WithDetail("field", "email").WithDetail("rule", "invitation")
			}
			user.Role, user.QuotaBytes = inv.Role, inv.QuotaBytes
			// Used up; if making the account fails, the rollback keeps it.
			if err := gtx.Exec(`DELETE FROM invitations WHERE id = ?`, inv.ID).Error; err != nil {
				return err
			}
		}
		if err := tx.User.WithContext(ctx).Create(user); err != nil {
			if database.IsUniqueViolation(err, "users_email_key") {
				return apperror.EmailTaken()
			}
			return err
		}
		if err := tx.Library.WithContext(ctx).Create(library); err != nil {
			return err
		}
		if err := tx.LibraryMember.WithContext(ctx).Create(&models.LibraryMember{
			LibraryID: library.ID, UserID: user.ID, Role: models.RoleOwner,
		}); err != nil {
			return err
		}
		return tx.Directory.WithContext(ctx).Create(&models.Directory{
			ID:         uuid.New(),
			LibraryID:  library.ID,
			ParentID:   nil, // the root
			Name:       "",
			MerkleHash: merkle.EmptyDirHash.String(),
		})
	})
	if err != nil {
		return dto.Registration{}, wrapInternal(err, "failed to register user")
	}

	return dto.Registration{UserID: user.ID, DefaultLibraryID: library.ID}, nil
}

// Login checks the email and password and issues a token pair, or where
// the account needs a sign-in code, emails one and returns a challenge
// (PROTOCOL.md §18.6). Unknown emails cost the same bcrypt work as wrong
// passwords, so response times don't reveal which emails are registered.
func (s *AuthService) Login(ctx context.Context, email, password string) (dto.SignIn, error) {
	invalid := apperror.UnauthorizedReason("invalid email or password", apperror.ReasonInvalidCredentials)

	u := s.q.User
	user, err := u.WithContext(ctx).Where(u.Email.Eq(normalizeEmail(email))).First()
	if err != nil {
		if database.IsNotFoundError(err) {
			_ = bcrypt.CompareHashAndPassword(s.dummyPasswordHash(), []byte(password))
			return dto.SignIn{}, invalid
		}
		return dto.SignIn{}, apperror.Internal("failed to look up user", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return dto.SignIn{}, invalid
	}
	// Only after the password, so these don't reveal which accounts exist.
	if user.DisabledAt != nil {
		return dto.SignIn{}, apperror.AccountDisabled()
	}
	if s.cfg.Email.Enabled() {
		if user.EmailVerifiedAt == nil {
			return dto.SignIn{}, s.askToConfirm(ctx, user.ID, user.Email)
		}
		if user.TwoFactor || s.cfg.RequireTwoFactor {
			ch, err := s.challenge(ctx, user.ID, user.Email)
			if err != nil {
				return dto.SignIn{}, err
			}
			return dto.SignIn{Challenge: &ch}, nil
		}
	}

	tokens, err := s.issueTokens(ctx, s.q, user.ID)
	return dto.SignIn{Tokens: tokens}, err
}

// CheckPassword reports whether password is the account's, for changes
// that ask for it again (wrong_password).
func (s *AuthService) CheckPassword(ctx context.Context, userID uuid.UUID, password string) error {
	u := s.q.User
	user, err := u.WithContext(ctx).Where(u.ID.Eq(userID)).First()
	if err != nil {
		return wrapInternal(err, "failed to look up user")
	}
	if bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)) != nil {
		return apperror.WrongPassword()
	}
	return nil
}

var errRefreshReuse = errors.New("refresh token reuse")

// Refresh rotates a refresh token: the presented token is revoked and a
// new pair is issued. Presenting an already-revoked token means it leaked
// (or a client raced itself), so every active token of that user is
// revoked and they must log in again.
func (s *AuthService) Refresh(ctx context.Context, rawToken string) (dto.AuthTokens, error) {
	invalid := apperror.UnauthorizedReason("invalid refresh token", apperror.ReasonInvalidToken)
	now := s.now()

	var tokens dto.AuthTokens
	var reusedBy uuid.UUID
	err := s.q.Transaction(func(tx *repository.Query) error {
		rt := tx.RefreshToken
		tok, err := rt.WithContext(ctx).Where(rt.TokenHash.Eq(hashToken(rawToken))).First()
		if err != nil {
			if database.IsNotFoundError(err) {
				return invalid
			}
			return err
		}
		// Disabling deletes the account's tokens, but one may have been
		// issued as it happened.
		u := tx.User
		owner, err := u.WithContext(ctx).Where(u.ID.Eq(tok.UserID)).First()
		if err != nil {
			return err
		}
		if owner.DisabledAt != nil {
			return apperror.AccountDisabled()
		}
		if tok.RevokedAt != nil {
			reusedBy = tok.UserID
			return errRefreshReuse
		}
		if !now.Before(tok.ExpiresAt) {
			return invalid
		}

		// The revoked_at IS NULL guard makes rotation atomic: of two
		// concurrent refreshes with one token, only one wins.
		info, err := rt.WithContext(ctx).Where(rt.ID.Eq(tok.ID), rt.RevokedAt.IsNull()).Update(rt.RevokedAt, now)
		if err != nil {
			return err
		}
		if info.RowsAffected == 0 {
			reusedBy = tok.UserID
			return errRefreshReuse
		}

		tokens, err = s.issueTokens(ctx, tx, tok.UserID)
		return err
	})

	if errors.Is(err, errRefreshReuse) {
		slog.WarnContext(ctx, "refresh token reused; revoking all of the user's refresh tokens", "user_id", reusedBy)
		if err := s.revokeAll(ctx, reusedBy); err != nil {
			return dto.AuthTokens{}, apperror.Internal("failed to revoke refresh tokens", err)
		}
		return dto.AuthTokens{}, invalid
	}
	if err != nil {
		return dto.AuthTokens{}, wrapInternal(err, "failed to refresh token")
	}
	return tokens, nil
}

// Logout revokes one of the user's refresh tokens. Unknown or already
// revoked tokens are not an error, so logout is idempotent.
// RefreshTTL is how long a refresh token lasts.
func (s *AuthService) RefreshTTL() time.Duration { return s.cfg.RefreshTTL }

func (s *AuthService) Logout(ctx context.Context, userID uuid.UUID, rawToken string) error {
	rt := s.q.RefreshToken
	_, err := rt.WithContext(ctx).
		Where(rt.TokenHash.Eq(hashToken(rawToken)), rt.UserID.Eq(userID), rt.RevokedAt.IsNull()).
		Update(rt.RevokedAt, s.now())
	if err != nil {
		return apperror.Internal("failed to revoke refresh token", err)
	}
	return nil
}

func (s *AuthService) revokeAll(ctx context.Context, userID uuid.UUID) error {
	rt := s.q.RefreshToken
	_, err := rt.WithContext(ctx).Where(rt.UserID.Eq(userID), rt.RevokedAt.IsNull()).Update(rt.RevokedAt, s.now())
	return err
}

func (s *AuthService) issueTokens(ctx context.Context, q *repository.Query, userID uuid.UUID) (dto.AuthTokens, error) {
	access, err := jwtutil.Encode(userID, s.cfg.JWTSecret, s.cfg.AccessTTL)
	if err != nil {
		return dto.AuthTokens{}, apperror.Internal("failed to sign access token", err)
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return dto.AuthTokens{}, apperror.Internal("failed to generate refresh token", err)
	}
	refresh := base64.RawURLEncoding.EncodeToString(raw)

	if err := q.RefreshToken.WithContext(ctx).Create(&models.RefreshToken{
		ID:        uuid.New(),
		UserID:    userID,
		TokenHash: hashToken(refresh),
		ExpiresAt: s.now().Add(s.cfg.RefreshTTL),
	}); err != nil {
		return dto.AuthTokens{}, apperror.Internal("failed to store refresh token", err)
	}

	return dto.AuthTokens{AccessToken: access, RefreshToken: refresh, ExpiresIn: s.cfg.AccessTTL}, nil
}

func (s *AuthService) dummyPasswordHash() []byte {
	s.dummyHashOnce.Do(func() {
		s.dummyHash, _ = bcrypt.GenerateFromPassword([]byte("gosync-timing-equalizer"), s.cfg.BcryptCost)
	})
	return s.dummyHash
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}
