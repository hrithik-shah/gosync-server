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
	// Size and FileCount are the root directory's (PROTOCOL.md §17).
	Size        int64
	FileCount   int64
	Owner       UserSummary // the earliest owner
	MemberCount int64
	Tags        []string // in the order they were added; never nil
	CreatedAt   time.Time
}

// UserSummary is how a library shows a user to its members.
type UserSummary struct {
	ID    uuid.UUID
	Name  string
	Email string
}

// Member is one user's access to a library (PROTOCOL.md §16).
type Member struct {
	User      UserSummary
	Role      models.Role
	CreatedAt time.Time
}
