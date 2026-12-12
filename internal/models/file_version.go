package models

import (
	"time"

	"github.com/google/uuid"
)

// FileVersion is immutable content metadata. Versions and their parent
// links form a DAG per file.
type FileVersion struct {
	ID          uuid.UUID `gorm:"type:uuid;primaryKey"` // client-generated
	FileID      uuid.UUID `gorm:"type:uuid"`
	Size        int64
	ContentHash string
	Mtime       time.Time
	DeviceID    *uuid.UUID `gorm:"type:uuid"`
	CreatedAt   time.Time
	Seq         int64 // seq of the event that created it

	// Squashing (PROTOCOL.md §13.5): set once a newer version from the
	// same device replaced this one. The row stays; its chunks go.
	SquashedAt   *time.Time
	SquashedInto *uuid.UUID `gorm:"type:uuid"`

	// The background content check (PROTOCOL.md §13.4).
	VerifiedAt       *time.Time
	ContentOK        *bool `gorm:"column:content_ok"`
	VerifyLeaseUntil *time.Time
}

// FileVersionParent links a version to one of the versions it was
// derived from.
type FileVersionParent struct {
	VersionID uuid.UUID `gorm:"type:uuid;primaryKey"`
	ParentID  uuid.UUID `gorm:"type:uuid;primaryKey"`
}
