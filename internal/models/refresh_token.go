package models

import (
	"time"

	"github.com/google/uuid"
)

type RefreshToken struct {
	ID     uuid.UUID `gorm:"type:uuid;primaryKey"`
	UserID uuid.UUID `gorm:"type:uuid"`

	// SHA-256 (hex) of the token. The raw token is never stored, so a
	// database leak alone can't be used to log in.
	TokenHash string

	ExpiresAt time.Time
	RevokedAt *time.Time // set on logout or rotation
	CreatedAt time.Time
}
