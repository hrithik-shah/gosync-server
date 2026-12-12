package jwtutil

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// Download links (api/PROTOCOL.md §10.3) carry a JWT that grants one
// user a read of one version's content until it expires. It is signed
// with a key derived from the JWT secret, not the secret itself, so a
// download token can never pass as an access token or the reverse.
const downloadAudience = "gosync-download"

// Download is what a download token grants.
type Download struct {
	UserID    uuid.UUID
	LibraryID uuid.UUID
	FileID    uuid.UUID
	VersionID uuid.UUID
}

type downloadClaims struct {
	LibraryID uuid.UUID `json:"lib"`
	FileID    uuid.UUID `json:"file"`
	VersionID uuid.UUID `json:"ver"`
	jwt.RegisteredClaims
}

func downloadKey(secret string) []byte {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("gosync download link v1"))
	return m.Sum(nil)
}

// EncodeDownload returns a token for d that expires after ttl, and when.
func EncodeDownload(d Download, secret string, ttl time.Duration) (string, time.Time, error) {
	if secret == "" {
		return "", time.Time{}, ErrEmptySecret
	}
	now := time.Now()
	expires := now.Add(ttl)
	claims := downloadClaims{
		LibraryID: d.LibraryID,
		FileID:    d.FileID,
		VersionID: d.VersionID,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   d.UserID.String(),
			Issuer:    issuer,
			Audience:  jwt.ClaimStrings{downloadAudience},
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expires),
		},
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(downloadKey(secret))
	return token, expires.Truncate(time.Second), err
}

// DecodeDownload verifies a download token, with the same checks as
// Decode plus the download audience. It returns ErrTokenExpired or
// ErrInvalidToken.
func DecodeDownload(rawToken, secret string) (Download, error) {
	if secret == "" {
		return Download{}, ErrEmptySecret
	}
	claims := &downloadClaims{}
	_, err := jwt.ParseWithClaims(rawToken, claims,
		func(*jwt.Token) (any, error) { return downloadKey(secret), nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithIssuer(issuer),
		jwt.WithAudience(downloadAudience),
		jwt.WithLeeway(leeway),
	)
	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return Download{}, ErrTokenExpired
		}
		return Download{}, ErrInvalidToken
	}
	userID, err := uuid.Parse(claims.Subject)
	if err != nil || userID == uuid.Nil || claims.LibraryID == uuid.Nil || claims.FileID == uuid.Nil || claims.VersionID == uuid.Nil {
		return Download{}, ErrInvalidToken
	}
	return Download{UserID: userID, LibraryID: claims.LibraryID, FileID: claims.FileID, VersionID: claims.VersionID}, nil
}
