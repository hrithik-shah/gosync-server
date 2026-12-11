package dto

import (
	"time"

	"github.com/google/uuid"
)

type CreateDeviceInput struct {
	ID       uuid.UUID
	Name     string
	Platform string
}

type Device struct {
	ID         uuid.UUID
	Name       string
	Platform   string
	CreatedAt  time.Time
	LastSeenAt *time.Time
	RevokedAt  *time.Time
	SyncStates []DeviceSyncState
}

type DeviceSyncState struct {
	LibraryID uuid.UUID
	AckedSeq  int64
	RootHash  string
	UpdatedAt time.Time
}

type SyncStateInput struct {
	LibraryID uuid.UUID
	AckedSeq  int64
	RootHash  string
}
