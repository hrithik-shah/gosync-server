package service

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/repository"
	"gosync/internal/database"
)

// newToken is a random token for a link or challenge; only its SHA-256
// (hashToken) is stored.
func newToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", apperror.Internal("failed to make a token", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// newCode is a sign-in code: signInCodeDigits random digits.
func newCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", apperror.Internal("failed to make a sign-in code", err)
	}
	return fmt.Sprintf("%0*d", signInCodeDigits, n.Int64()), nil
}

// codeHash keys a code's hash with its challenge's token, which only the
// client has, so the stored hashes can't be tried against every code.
func codeHash(challenge, code string) string {
	return hashToken(challenge + ":" + code)
}

// ── signing up by email (PROTOCOL.md §18.5) ──

// SignUp emails a link to finish signing up: an invitation the person
// asks for themselves, valid for SignUpLinkTTL. An address that already
// has an account is told so instead. The answer is the same either way,
// and also when the address has had too many such emails lately, so it
// doesn't reveal who has an account.
func (s *AuthService) SignUp(ctx context.Context, email string) error {
	if !s.cfg.OpenRegistration {
		return apperror.RegistrationClosed()
	}
	mailer := s.cfg.Email
	if !mailer.Enabled() {
		return apperror.EmailDisabled()
	}
	email = normalizeEmail(email)
	ok, err := mailer.allowStranger(ctx, email)
	if err != nil || !ok {
		return err
	}

	db := s.db.WithContext(ctx)
	var taken bool
	if err := db.Raw(`SELECT EXISTS (SELECT 1 FROM users WHERE email = ?)`, email).Scan(&taken).Error; err != nil {
		return apperror.Internal("failed to look up the email", err)
	}
	if taken {
		return mailer.sendAlreadySignedUp(ctx, email)
	}

	token, err := newToken()
	if err != nil {
		return err
	}
	now := s.now()
	// Sending inside the transaction means a link that couldn't be sent
	// never replaces one that was.
	return wrapInternal(db.Transaction(func(tx *gorm.DB) error {
		if err := upsertSelfSignUp(tx, email, hashToken(token), now, now.Add(SignUpLinkTTL)); err != nil {
			return err
		}
		return mailer.sendSignUp(ctx, email, token)
	}), "failed to sign up")
}

// ── confirming addresses (§18.5) ──

// askToConfirm emails the account a link to confirm its address, unless
// it has had too many emails lately, and answers email_unverified.
func (s *AuthService) askToConfirm(ctx context.Context, userID uuid.UUID, email string) error {
	if err := s.cfg.Email.allowAccount(ctx, email); err != nil {
		var ae *apperror.AppError
		if errors.As(err, &ae) && ae.Code == apperror.CodeRateLimited {
			return apperror.EmailUnverified() // the last link still works
		}
		return err
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		token, err := upsertConfirmation(tx, userID, email, s.now())
		if err != nil {
			return err
		}
		return s.cfg.Email.sendConfirm(ctx, email, token, false)
	})
	if err != nil {
		return wrapInternal(err, "failed to ask to confirm the email")
	}
	return apperror.EmailUnverified()
}

// upsertConfirmation makes a link that confirms email for the account,
// replacing an earlier one for the same address, and returns its token.
func upsertConfirmation(tx *gorm.DB, userID uuid.UUID, email string, now time.Time) (string, error) {
	token, err := newToken()
	if err != nil {
		return "", err
	}
	if err := tx.Exec(`DELETE FROM email_confirmations WHERE expires_at < ?`, now).Error; err != nil {
		return "", err
	}
	err = tx.Exec(`
		INSERT INTO email_confirmations (id, user_id, email, token_hash, created_at, expires_at)
		VALUES (@id, @user, @email, @hash, @now, @expires)
		ON CONFLICT (user_id, email) DO UPDATE SET
			token_hash = EXCLUDED.token_hash, created_at = EXCLUDED.created_at, expires_at = EXCLUDED.expires_at`,
		map[string]any{
			"id": uuid.New(), "user": userID, "email": email, "hash": hashToken(token),
			"now": now, "expires": now.Add(ConfirmLinkTTL),
		}).Error
	return token, err
}

// ConfirmEmail confirms the address a link was sent to, and returns it.
// A new address an admin gave the account replaces the old one now. The
// account's other links stop working.
func (s *AuthService) ConfirmEmail(ctx context.Context, token string) (string, error) {
	now := s.now()
	var email string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rows []struct {
			UserID    uuid.UUID
			Email     string
			ExpiresAt time.Time
		}
		if err := tx.Raw(`SELECT user_id, email, expires_at FROM email_confirmations WHERE token_hash = ? FOR UPDATE`,
			hashToken(token)).Scan(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 || !now.Before(rows[0].ExpiresAt) {
			return apperror.InvalidLink()
		}
		c := rows[0]
		if err := tx.Exec(`UPDATE users SET email = ?, email_verified_at = ?, updated_at = ? WHERE id = ?`,
			c.Email, now, now, c.UserID).Error; err != nil {
			if database.IsUniqueViolation(err, "users_email_key") {
				return apperror.EmailTaken()
			}
			return err
		}
		if err := tx.Exec(`DELETE FROM email_confirmations WHERE user_id = ?`, c.UserID).Error; err != nil {
			return err
		}
		// An invitation to the address can no longer make an account.
		if err := tx.Exec(`DELETE FROM invitations WHERE email = ?`, c.Email).Error; err != nil {
			return err
		}
		email = c.Email
		return nil
	})
	if err != nil {
		return "", wrapInternal(err, "failed to confirm the email")
	}
	return email, nil
}

// ── sign-in codes (§18.6) ──

// challenge emails the account a sign-in code and returns the challenge
// it answers. Over the per-address email limit, it answers 429.
func (s *AuthService) challenge(ctx context.Context, userID uuid.UUID, email string) (dto.Challenge, error) {
	if err := s.cfg.Email.allowAccount(ctx, email); err != nil {
		return dto.Challenge{}, err
	}
	token, err := newToken()
	if err != nil {
		return dto.Challenge{}, err
	}
	code, err := newCode()
	if err != nil {
		return dto.Challenge{}, err
	}
	now := s.now()
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`DELETE FROM sign_in_challenges WHERE expires_at < ?`, now).Error; err != nil {
			return err
		}
		if err := tx.Exec(`
			INSERT INTO sign_in_challenges (id, user_id, token_hash, code_hash, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?)`,
			uuid.New(), userID, hashToken(token), codeHash(token, code), now, now.Add(SignInCodeTTL)).Error; err != nil {
			return err
		}
		return s.cfg.Email.sendCode(ctx, email, code)
	})
	if err != nil {
		return dto.Challenge{}, wrapInternal(err, "failed to send a sign-in code")
	}
	return dto.Challenge{Token: token, ExpiresIn: SignInCodeTTL}, nil
}

// CompleteSignIn answers a challenge with the emailed code, and issues a
// token pair. A wrong code counts against the challenge, which stops
// working after SignInCodeAttempts of them; a used or expired one, too.
func (s *AuthService) CompleteSignIn(ctx context.Context, challenge, code string) (dto.AuthTokens, error) {
	code = strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' {
			return -1
		}
		return r
	}, code)
	again := apperror.UnauthorizedReason("this sign-in has expired or had too many wrong codes: sign in again",
		apperror.ReasonInvalidChallenge)
	now := s.now()

	var tokens dto.AuthTokens
	var refused error // an answer that still commits the transaction
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rows []struct {
			ID        uuid.UUID
			UserID    uuid.UUID
			CodeHash  string
			Attempts  int
			ExpiresAt time.Time
		}
		if err := tx.Raw(`SELECT id, user_id, code_hash, attempts, expires_at FROM sign_in_challenges WHERE token_hash = ? FOR UPDATE`,
			hashToken(challenge)).Scan(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			refused = again
			return nil
		}
		c := rows[0]
		if !now.Before(c.ExpiresAt) {
			refused = again
			return tx.Exec(`DELETE FROM sign_in_challenges WHERE id = ?`, c.ID).Error
		}
		if subtle.ConstantTimeCompare([]byte(codeHash(challenge, code)), []byte(c.CodeHash)) != 1 {
			left := SignInCodeAttempts - c.Attempts - 1
			if left <= 0 {
				slog.WarnContext(ctx, "too many wrong sign-in codes", "user_id", c.UserID)
				refused = again
				return tx.Exec(`DELETE FROM sign_in_challenges WHERE id = ?`, c.ID).Error
			}
			refused = apperror.UnauthorizedReason("the code is wrong", apperror.ReasonInvalidCode).
				WithDetail("attempts_left", left)
			return tx.Exec(`UPDATE sign_in_challenges SET attempts = attempts + 1 WHERE id = ?`, c.ID).Error
		}
		if err := tx.Exec(`DELETE FROM sign_in_challenges WHERE id = ?`, c.ID).Error; err != nil {
			return err
		}
		var disabled []bool
		if err := tx.Raw(`SELECT disabled_at IS NOT NULL FROM users WHERE id = ?`, c.UserID).Scan(&disabled).Error; err != nil {
			return err
		}
		if len(disabled) == 0 {
			refused = again
			return nil
		}
		if disabled[0] {
			refused = apperror.AccountDisabled()
			return nil
		}
		var err error
		tokens, err = s.issueTokens(ctx, repository.Use(tx), c.UserID)
		return err
	})
	if err != nil {
		return dto.AuthTokens{}, wrapInternal(err, "failed to sign in")
	}
	if refused != nil {
		return dto.AuthTokens{}, refused
	}
	return tokens, nil
}

// SetTwoFactor turns sign-in codes on or off for the caller's account,
// with their password (§18.6).
func (s *AuthService) SetTwoFactor(ctx context.Context, userID uuid.UUID, on bool, password string) error {
	if err := s.CheckPassword(ctx, userID, password); err != nil {
		return err
	}
	if on && !s.cfg.Email.Enabled() {
		return apperror.EmailDisabled()
	}
	if !on && s.RequireTwoFactor() {
		return apperror.TwoFactorRequired()
	}
	err := s.db.WithContext(ctx).Exec(`UPDATE users SET two_factor = ?, updated_at = ? WHERE id = ?`, on, s.now(), userID).Error
	if err != nil {
		return apperror.Internal("failed to change sign-in codes", err)
	}
	return nil
}
