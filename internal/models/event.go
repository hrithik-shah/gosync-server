package models

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/datatypes"
)

type EventType string

// Event types from api/openapi.yaml (Event.type). Adding one needs a
// migration that extends the events.type CHECK constraint.
const (
	EventDirCreated     EventType = "dir_created"
	EventDirRenamed     EventType = "dir_renamed"
	EventDirMoved       EventType = "dir_moved"
	EventDirDeleted     EventType = "dir_deleted"
	EventDirRestored    EventType = "dir_restored"
	EventFileCreated    EventType = "file_created"
	EventFileRenamed    EventType = "file_renamed"
	EventFileMoved      EventType = "file_moved"
	EventFileDeleted    EventType = "file_deleted"
	EventFileRestored   EventType = "file_restored"
	EventVersionCreated EventType = "version_created"
	EventDirTagged      EventType = "dir_tagged"
	EventDirUntagged    EventType = "dir_untagged"
	EventFileTagged     EventType = "file_tagged"
	EventFileUntagged   EventType = "file_untagged"
)

// Event is one entry in a library's log. (LibraryID, Seq) is the key.
type Event struct {
	LibraryID uuid.UUID `gorm:"type:uuid;primaryKey"`
	Seq       int64     `gorm:"primaryKey;autoIncrement:false"`
	Type      EventType
	FileID    *uuid.UUID `gorm:"type:uuid"`
	DirID     *uuid.UUID `gorm:"type:uuid"`
	VersionID *uuid.UUID `gorm:"type:uuid"`
	DeviceID  *uuid.UUID `gorm:"type:uuid"` // nil for server-originated events
	Payload   datatypes.JSON
	CreatedAt time.Time
}
