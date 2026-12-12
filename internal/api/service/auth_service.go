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
}

type AuthService struct {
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
	return &AuthService{q: repository.Use(db), cfg: cfg, now: func() time.Time { return time.Now().UTC() }}
}

// Register creates a user together with their default library: the
// library, the owner membership and the empty root directory, in one
// transaction.
func (s *AuthService) Register(ctx context.Context, in dto.RegisterInput) (dto.Registration, error) {
	if len(in.Password) > maxPasswordBytes {
		return dto.Registration{}, apperror.BadRequest("password must be at most 72 bytes").
			WithDetail("field", "password").WithDetail("rule", "max_bytes")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), s.cfg.BcryptCost)
	if err != nil {
		return dto.Registration{}, apperror.Internal("failed to hash password", err)
	}

	user := &models.User{
		ID:           uuid.New(),
		Name:         strings.TrimSpace(in.Name),
		Email:        normalizeEmail(in.Email),
		PasswordHash: string(hash),
		Role:         "USER",
	}
	library := &models.Library{ID: uuid.New(), Name: config.DefaultLibraryName, EventSeq: 0, MinRetainedSeq: 1}

	err = s.q.Transaction(func(tx *repository.Query) error {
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

// Login checks the email and password and issues a token pair. Unknown
// emails cost the same bcrypt work as wrong passwords, so response times
// don't reveal which emails are registered.
func (s *AuthService) Login(ctx context.Context, email, password string) (dto.AuthTokens, error) {
	invalid := apperror.UnauthorizedReason("invalid email or password", apperror.ReasonInvalidCredentials)

	u := s.q.User
	user, err := u.WithContext(ctx).Where(u.Email.Eq(normalizeEmail(email))).First()
	if err != nil {
		if database.IsNotFoundError(err) {
			_ = bcrypt.CompareHashAndPassword(s.dummyPasswordHash(), []byte(password))
			return dto.AuthTokens{}, invalid
		}
		return dto.AuthTokens{}, apperror.Internal("failed to look up user", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return dto.AuthTokens{}, invalid
	}

	return s.issueTokens(ctx, s.q, user.ID)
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
