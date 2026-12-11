package models

import (
	"time"

	"github.com/google/uuid"
)

// Blob is one stored copy of a distinct content, keyed by its SHA-256.
type Blob struct {
	Hash       string `gorm:"primaryKey"`
	Size       int64
	StorageKey string // unique per upload
	CreatedAt  time.Time
	LastUsedAt time.Time
}

// LibraryBlob grants a library the use of a blob. A library gets one only
// by uploading the bytes itself.
type LibraryBlob struct {
	LibraryID  uuid.UUID `gorm:"type:uuid;primaryKey"`
	Hash       string    `gorm:"primaryKey"`
	CreatedAt  time.Time
	LastUsedAt time.Time
}

// VersionChunk is one entry of a version's manifest: bytes
// [Start, Start+Size) of the file are the blob ChunkHash.
type VersionChunk struct {
	VersionID uuid.UUID `gorm:"type:uuid;primaryKey"`
	Idx       int       `gorm:"primaryKey"`
	ChunkHash string
	Start     int64
	Size      int64
}
