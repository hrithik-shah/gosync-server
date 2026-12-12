package payload

import (
	"time"

	"github.com/google/uuid"

	"gosync/internal/api/dto"
)

// Response bodies for directories, files, versions and sync are the dto
// types, which are already in the contract's wire format (see dto).
type (
	Directory         = dto.Directory
	File              = dto.File
	Version           = dto.Version
	VersionChunks     = dto.VersionChunks
	DirectoryMutation = dto.DirectoryMutation
	FileMutation      = dto.FileMutation
	VersionMutation   = dto.VersionMutation
	ChildPage         = dto.ChildPage
	VersionPage       = dto.VersionPage
	SyncPlan          = dto.SyncPlan
	EventPage         = dto.EventPage
	TreeResponse      = dto.TreeResponse
)

// Names are validated by the service (invalid_name), not here, so their
// rules live in one place.

type CreateDirectoryRequest struct {
	ID       string `json:"id" validate:"required,uuid"`
	ParentID string `json:"parent_id" validate:"required,uuid"`
	Name     string `json:"name" validate:"required"`
}

// UpdateItemRequest renames and/or moves; at least one field is needed.
type UpdateItemRequest struct {
	Name     *string `json:"name"`
	ParentID *string `json:"parent_id" validate:"omitempty,uuid"`
}

type RestoreRequest struct {
	ParentID *string `json:"parent_id" validate:"omitempty,uuid"`
	Name     *string `json:"name"`
}

type NewVersion struct {
	ID          string     `json:"id" validate:"required,uuid"`
	Size        *int64     `json:"size" validate:"required,gte=0"`
	ContentHash string     `json:"content_hash" validate:"required,sha256hex"`
	Mtime       time.Time  `json:"mtime" validate:"required"`
	Chunks      []ChunkRef `json:"chunks" validate:"omitempty,min=1,dive"`
}

// ChunkRef is one chunk of a new version's content (PROTOCOL.md §13).
type ChunkRef struct {
	Hash string `json:"hash" validate:"required,sha256hex"`
	Size *int64 `json:"size" validate:"required,gte=1"`
}

type CreateFileRequest struct {
	ID       string     `json:"id" validate:"required,uuid"`
	ParentID string     `json:"parent_id" validate:"required,uuid"`
	Name     string     `json:"name" validate:"required"`
	Version  NewVersion `json:"version" validate:"required"`
}

type CreateVersionRequest struct {
	NewVersion
	ParentVersionIDs []string `json:"parent_version_ids" validate:"required,min=1,max=32,unique,dive,uuid"`
	Squash           bool     `json:"squash"`
}

type SyncPlanRequest struct {
	CursorSeq *int64 `json:"cursor_seq" validate:"required,gte=0"`
	RootHash  string `json:"root_hash" validate:"required,sha256hex"`
}

type SyncTreeDirectory struct {
	ID            string `json:"id" validate:"required,uuid"`
	EntriesCursor string `json:"entries_cursor"`
}

type SyncTreeRequest struct {
	Directories []SyncTreeDirectory `json:"directories" validate:"required,min=1,max=100,dive"`
}

func (v NewVersion) Input() dto.NewVersionInput {
	in := dto.NewVersionInput{
		ID:          uuid.MustParse(v.ID), // validated
		Size:        *v.Size,
		ContentHash: v.ContentHash,
		Mtime:       v.Mtime,
	}
	if v.Chunks != nil {
		in.Chunks = make([]dto.ChunkRef, len(v.Chunks))
		for i, c := range v.Chunks {
			in.Chunks[i] = dto.ChunkRef{Hash: c.Hash, Size: *c.Size}
		}
	}
	return in
}

// UUIDs parses already-validated UUID strings.
func UUIDs(ss []string) []uuid.UUID {
	out := make([]uuid.UUID, len(ss))
	for i, s := range ss {
		out[i] = uuid.MustParse(s)
	}
	return out
}

// OptionalUUID parses an already-validated optional UUID string.
func OptionalUUID(s *string) *uuid.UUID {
	if s == nil {
		return nil
	}
	id := uuid.MustParse(*s)
	return &id
}

type MissingBlobsRequest struct {
	Hashes []string `json:"hashes" validate:"required,min=1,max=1000,unique,dive,sha256hex"`
}

type MissingBlobsResponse struct {
	Missing []string `json:"missing"`
}

// DownloadLink is a short-lived URL that downloads one version's content
// without an Authorization header (api/PROTOCOL.md §10.3).
type DownloadLink struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}
