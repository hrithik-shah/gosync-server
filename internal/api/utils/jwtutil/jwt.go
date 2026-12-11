// Package jwtutil issues and verifies the API's access tokens: short-lived
// HS256 JWTs whose subject is the user ID. Refresh tokens are opaque random
// strings stored hashed in the database, not JWTs.
package jwtutil

import (
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const (
	issuer = "gosync"

	// leeway tolerates small clock differences between servers.
	leeway = 30 * time.Second
)

var (
	ErrInvalidToken = errors.New("invalid token")
	ErrTokenExpired = errors.New("token expired")
	ErrEmptySecret  = errors.New("jwt secret is empty")
)

// Encode returns a signed access token for userID that expires after ttl.
func Encode(userID uuid.UUID, secret string, ttl time.Duration) (string, error) {
	if secret == "" {
		return "", ErrEmptySecret
	}

	now := time.Now()
	claims := jwt.RegisteredClaims{
		Subject:   userID.String(),
		Issuer:    issuer,
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
	}

	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
}

// Decode verifies rawToken and returns the user ID in its subject. It
// returns ErrTokenExpired for an expired token (the client should refresh)
// and ErrInvalidToken for anything else wrong with it (the client should
// log in again).
//
// Verification pins the algorithm to HS256, so a token signed with
// "none" or a different algorithm is rejected, and requires exp, iat and
// the gosync issuer.
func Decode(rawToken, secret string) (uuid.UUID, error) {
	if secret == "" {
		return uuid.Nil, ErrEmptySecret
	}

	claims := &jwt.RegisteredClaims{}
	_, err := jwt.ParseWithClaims(rawToken, claims,
		func(*jwt.Token) (any, error) { return []byte(secret), nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithIssuer(issuer),
		jwt.WithLeeway(leeway),
	)
	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return uuid.Nil, ErrTokenExpired
		}
		return uuid.Nil, ErrInvalidToken
	}

	userID, err := uuid.Parse(claims.Subject)
	if err != nil || userID == uuid.Nil {
		return uuid.Nil, ErrInvalidToken
	}

	return userID, nil
}
