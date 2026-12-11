package jwtutil

import (
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const secret = "test-secret-that-is-at-least-32-bytes-long"

func sign(t *testing.T, method jwt.SigningMethod, key any, claims jwt.Claims) string {
	t.Helper()
	s, err := jwt.NewWithClaims(method, claims).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRoundTrip(t *testing.T) {
	userID := uuid.New()
	token, err := Encode(userID, secret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(token, secret)
	if err != nil {
		t.Fatal(err)
	}
	if got != userID {
		t.Errorf("user ID = %v, want %v", got, userID)
	}
}

func TestDecodeRejects(t *testing.T) {
	userID := uuid.New()
	now := time.Now()
	good := jwt.RegisteredClaims{
		Subject:   userID.String(),
		Issuer:    issuer,
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute)),
	}
	with := func(edit func(*jwt.RegisteredClaims)) jwt.RegisteredClaims {
		c := good
		edit(&c)
		return c
	}

	tests := []struct {
		name  string
		token string
		want  error
	}{
		{"expired", sign(t, jwt.SigningMethodHS256, []byte(secret), with(func(c *jwt.RegisteredClaims) {
			c.ExpiresAt = jwt.NewNumericDate(now.Add(-time.Hour))
		})), ErrTokenExpired},
		{"wrong secret", sign(t, jwt.SigningMethodHS256, []byte("another-secret-of-sufficient-length!"), good), ErrInvalidToken},
		{"other HMAC algorithm", sign(t, jwt.SigningMethodHS512, []byte(secret), good), ErrInvalidToken},
		{"alg none", sign(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, good), ErrInvalidToken},
		{"no exp", sign(t, jwt.SigningMethodHS256, []byte(secret), with(func(c *jwt.RegisteredClaims) {
			c.ExpiresAt = nil
		})), ErrInvalidToken},
		{"wrong issuer", sign(t, jwt.SigningMethodHS256, []byte(secret), with(func(c *jwt.RegisteredClaims) {
			c.Issuer = "someone-else"
		})), ErrInvalidToken},
		{"issued in the future", sign(t, jwt.SigningMethodHS256, []byte(secret), with(func(c *jwt.RegisteredClaims) {
			c.IssuedAt = jwt.NewNumericDate(now.Add(time.Hour))
		})), ErrInvalidToken},
		{"subject not a UUID", sign(t, jwt.SigningMethodHS256, []byte(secret), with(func(c *jwt.RegisteredClaims) {
			c.Subject = "admin"
		})), ErrInvalidToken},
		{"nil UUID subject", sign(t, jwt.SigningMethodHS256, []byte(secret), with(func(c *jwt.RegisteredClaims) {
			c.Subject = uuid.Nil.String()
		})), ErrInvalidToken},
		{"garbage", "not-a-token", ErrInvalidToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Decode(tt.token, secret); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestEmptySecret(t *testing.T) {
	if _, err := Encode(uuid.New(), "", time.Minute); !errors.Is(err, ErrEmptySecret) {
		t.Errorf("Encode err = %v, want ErrEmptySecret", err)
	}
	if _, err := Decode("x", ""); !errors.Is(err, ErrEmptySecret) {
		t.Errorf("Decode err = %v, want ErrEmptySecret", err)
	}
}
