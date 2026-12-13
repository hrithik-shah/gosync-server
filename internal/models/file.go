package models

import (
	"time"

	"github.com/google/uuid"
)

// File holds a file's identity and placement. Content lives in
// FileVersion; the current versions are its FileHead rows.
type File struct {
	ID         uuid.UUID `gorm:"type:uuid;primaryKey"` // client-generated
	LibraryID  uuid.UUID `gorm:"type:uuid"`
	ParentID   uuid.UUID `gorm:"type:uuid"`
	Name       string
	MerkleHash string
	Size       int64 // the newest head's size (PROTOCOL.md §17)
	CreatedAt  time.Time
	CreatedSeq int64 // seq of the file_created event
	UpdatedSeq int64
	DeletedAt  *time.Time
	DeletedSeq *int64 // seq of the event that deleted it
}

// FileHead marks a version as a current head of its file's version DAG.
// More than one head means the file is in conflict.
type FileHead struct {
	FileID    uuid.UUID `gorm:"type:uuid;primaryKey"`
	VersionID uuid.UUID `gorm:"type:uuid;primaryKey"`
}
