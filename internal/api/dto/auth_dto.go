// Package dto holds the types services return to controllers. Request and
// response shapes live in package payload.
package dto

import (
	"time"

	"github.com/google/uuid"
)

type RegisterInput struct {
	Email    string
	Name     string
	Password string
	// Invitation is an invitation's token (PROTOCOL.md §18.4). Without
	// one, signing up needs OPEN_REGISTRATION.
	Invitation string
}

type Registration struct {
	UserID           uuid.UUID
	DefaultLibraryID uuid.UUID
}

type AuthTokens struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    time.Duration // access-token lifetime
}

// SignIn is what the right password gets: tokens, or where the account
// needs a sign-in code, a challenge to answer with the code emailed to it
// (PROTOCOL.md §18.6).
type SignIn struct {
	Tokens    AuthTokens
	Challenge *Challenge
}

type Challenge struct {
	Token     string
	ExpiresIn time.Duration
}
