package jwtutil

import (
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func TestDownloadRoundTrip(t *testing.T) {
	d := Download{UserID: uuid.New(), LibraryID: uuid.New(), FileID: uuid.New(), VersionID: uuid.New()}
	token, expires, err := EncodeDownload(d, secret, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if until := time.Until(expires); until < 9*time.Minute || until > 10*time.Minute {
		t.Errorf("expires in %v, want about 10m", until)
	}
	got, err := DecodeDownload(token, secret)
	if err != nil || got != d {
		t.Fatalf("DecodeDownload = %+v, %v; want %+v", got, err, d)
	}
}

// Download and access tokens must never stand in for each other.
func TestDownloadAndAccessTokensAreDistinct(t *testing.T) {
	user := uuid.New()
	access, err := Encode(user, secret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeDownload(access, secret); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("access token accepted as a download token: %v", err)
	}
	dl, _, err := EncodeDownload(Download{UserID: user, LibraryID: uuid.New(), FileID: uuid.New(), VersionID: uuid.New()}, secret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(dl, secret); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("download token accepted as an access token: %v", err)
	}
}

func TestDecodeDownloadRejects(t *testing.T) {
	d := Download{UserID: uuid.New(), LibraryID: uuid.New(), FileID: uuid.New(), VersionID: uuid.New()}
	expired, _, _ := EncodeDownload(d, secret, -time.Hour)
	other, _, _ := EncodeDownload(d, "another-secret-that-is-also-32-bytes-long", time.Minute)
	// Signed with the right key but meant for another audience.
	wrongAudience, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, downloadClaims{
		LibraryID: d.LibraryID, FileID: d.FileID, VersionID: d.VersionID,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject: d.UserID.String(), Issuer: issuer, Audience: jwt.ClaimStrings{"something-else"},
			IssuedAt: jwt.NewNumericDate(time.Now()), ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
		},
	}).SignedString(downloadKey(secret))
	missingVersion, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, downloadClaims{
		LibraryID: d.LibraryID, FileID: d.FileID,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject: d.UserID.String(), Issuer: issuer, Audience: jwt.ClaimStrings{downloadAudience},
			IssuedAt: jwt.NewNumericDate(time.Now()), ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
		},
	}).SignedString(downloadKey(secret))

	for name, tc := range map[string]struct {
		token string
		want  error
	}{
		"expired":         {expired, ErrTokenExpired},
		"other secret":    {other, ErrInvalidToken},
		"wrong audience":  {wrongAudience, ErrInvalidToken},
		"missing version": {missingVersion, ErrInvalidToken},
		"garbage":         {"not.a.token", ErrInvalidToken},
	} {
		if _, err := DecodeDownload(tc.token, secret); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
}
