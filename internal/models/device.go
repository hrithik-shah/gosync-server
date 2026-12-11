package models

import (
	"time"

	"github.com/google/uuid"
)

type Device struct {
	ID       uuid.UUID `gorm:"type:uuid;primaryKey"` // client-generated
	UserID   uuid.UUID `gorm:"type:uuid"`
	Name     string
	Platform string // macos, ios, web, cli or other

	CreatedAt  time.Time
	LastSeenAt *time.Time

	// RevokedAt is set when the user revokes the device. Requests that
	// carry a revoked device's X-Device-ID are rejected.
	RevokedAt *time.Time
}

// DeviceSyncState records how far a device has applied a library.
type DeviceSyncState struct {
	DeviceID  uuid.UUID `gorm:"type:uuid;primaryKey"`
	LibraryID uuid.UUID `gorm:"type:uuid;primaryKey"`
	AckedSeq  int64
	RootHash  string
	UpdatedAt time.Time
}
