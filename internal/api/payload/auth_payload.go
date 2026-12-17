// Package payload holds the request and response bodies of the API, as
// defined by api/openapi.yaml.
package payload

import (
	"time"

	"gosync/internal/api/dto"
)

type RegisterRequest struct {
	Email    string `json:"email" validate:"required,email,max=254"`
	Password string `json:"password" validate:"required,min=8,max=72"`
	Name     string `json:"name" validate:"required,min=1,max=255"`
	// Invitation is an invitation's token (PROTOCOL.md §18.4).
	Invitation string `json:"invitation" validate:"omitempty,max=128"`
}

// InvitationLookupRequest is POST /auth/invitation. The token travels in
// the body, not the path, so it stays out of request logs.
type InvitationLookupRequest struct {
	Invitation string `json:"invitation" validate:"required,max=128"`
}

type InvitationLookupResponse struct {
	Email     string    `json:"email"`
	ExpiresAt time.Time `json:"expires_at"`
}

type RegisterResponse struct {
	ID               string `json:"id"`
	DefaultLibraryID string `json:"default_library_id"`
}

type LoginRequest struct {
	Email    string `json:"email" validate:"required,email"`
	Password string `json:"password" validate:"required"`
	// RefreshInCookie asks for the refresh token in the browser session
	// cookie instead of the body (api/PROTOCOL.md §11.1).
	RefreshInCookie bool `json:"refresh_in_cookie"`
}

// RefreshRequest is the body of refresh and logout. Without a
// refresh_token, the session cookie's is used.
type RefreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// SignUpRequest is POST /auth/signup: where the server has email,
// signing up starts with an emailed link (PROTOCOL.md §18.5).
type SignUpRequest struct {
	Email string `json:"email" validate:"required,email,max=254"`
}

// VerifyEmailRequest is POST /auth/verify-email, with the token from the
// emailed link.
type VerifyEmailRequest struct {
	Token string `json:"token" validate:"required,max=128"`
}

type VerifyEmailResponse struct {
	Email string `json:"email"`
}

// ChallengeResponse is login's 202: the account needs the code emailed to
// it (PROTOCOL.md §18.6).
type ChallengeResponse struct {
	Challenge string `json:"challenge"`
	ExpiresIn int64  `json:"expires_in"` // seconds
}

// LoginCodeRequest is POST /auth/login/code.
type LoginCodeRequest struct {
	Challenge string `json:"challenge" validate:"required,max=128"`
	Code      string `json:"code" validate:"required,max=16"`
	// RefreshInCookie as for login.
	RefreshInCookie bool `json:"refresh_in_cookie"`
}

type AuthResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"` // absent when it went in the cookie
	ExpiresIn    int64  `json:"expires_in"`              // seconds
}

func FromRegistration(r dto.Registration) RegisterResponse {
	return RegisterResponse{ID: r.UserID.String(), DefaultLibraryID: r.DefaultLibraryID.String()}
}

func FromAuthTokens(t dto.AuthTokens) AuthResponse {
	return AuthResponse{
		AccessToken:  t.AccessToken,
		RefreshToken: t.RefreshToken,
		ExpiresIn:    int64(t.ExpiresIn.Seconds()),
	}
}
