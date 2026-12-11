package dto

import (
	"time"

	"github.com/google/uuid"

	"gosync/internal/models"
)

type Library struct {
	ID              uuid.UUID
	Name            string
	RootDirectoryID uuid.UUID
	Role            models.Role
	HeadSeq         int64
	MinRetainedSeq  int64
	RootHash        string
	BytesUsed       int64
	QuotaBytes      int64 // 0 = unlimited
	CreatedAt       time.Time
}
