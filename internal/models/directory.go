package models

import (
	"time"

	"github.com/google/uuid"
)

// Directory is a mutable row; its history lives in the event log. The
// library root has ParentID nil and an empty Name.
type Directory struct {
	ID         uuid.UUID  `gorm:"type:uuid;primaryKey"` // client-generated
	LibraryID  uuid.UUID  `gorm:"type:uuid"`
	ParentID   *uuid.UUID `gorm:"type:uuid"`
	Name       string
	MerkleHash string
	// Size and FileCount total the live files below, at any depth
	// (PROTOCOL.md §17). A tombstone keeps its totals from when it was
	// deleted.
	Size       int64
	FileCount  int64
	CreatedAt  time.Time
	CreatedSeq int64 // seq of the dir_created event; 0 for the root
	UpdatedSeq int64
	DeletedAt  *time.Time
	DeletedSeq *int64 // seq of the event that deleted it
}
