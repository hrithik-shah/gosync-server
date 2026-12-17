package dto

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// The Phase 1 types below carry JSON tags, unlike the Phase 0 DTOs:
// event payloads embed them and are stored as JSON, so they must already
// be in the wire format of api/openapi.yaml. Package payload aliases them.

// Version is one node of a file's version DAG (openapi: Version).
type Version struct {
	ID               uuid.UUID   `json:"id"`
	FileID           uuid.UUID   `json:"file_id"`
	ParentVersionIDs []uuid.UUID `json:"parent_version_ids"` // sorted by id bytes
	Size             int64       `json:"size"`
	ContentHash      string      `json:"content_hash"`
	Mtime            time.Time   `json:"mtime"`
	DeviceID         *uuid.UUID  `json:"device_id"`
	CreatedAt        time.Time   `json:"created_at"`
	Seq              int64       `json:"seq"`
	// SquashedInto is set on a squashed version: the version that
	// replaced it (PROTOCOL.md §13.5).
	SquashedInto *uuid.UUID `json:"squashed_into,omitempty"`
}

// Directory (openapi: Directory).
type Directory struct {
	ID         uuid.UUID  `json:"id"`
	LibraryID  uuid.UUID  `json:"library_id"`
	ParentID   *uuid.UUID `json:"parent_id"`
	Name       string     `json:"name"`
	MerkleHash string     `json:"merkle_hash"`
	// Size and FileCount total the live files below the directory, at
	// any depth (PROTOCOL.md §17). In an event's payload they are the
	// totals when the event happened.
	Size      int64 `json:"size"`
	FileCount int64 `json:"file_count"`
	// Tags in the order they were added (PROTOCOL.md §19). Never nil.
	Tags       []string   `json:"tags"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedSeq int64      `json:"updated_seq"`
	DeletedAt  *time.Time `json:"deleted_at"`
}

// File (openapi: File). Heads are sorted by version id bytes.
type File struct {
	ID         uuid.UUID  `json:"id"`
	LibraryID  uuid.UUID  `json:"library_id"`
	ParentID   uuid.UUID  `json:"parent_id"`
	Name       string     `json:"name"`
	Heads      []Version  `json:"heads"`
	Conflict   bool       `json:"conflict"`
	MerkleHash string     `json:"merkle_hash"`
	Tags       []string   `json:"tags"` // in the order they were added; never nil
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedSeq int64      `json:"updated_seq"`
	DeletedAt  *time.Time `json:"deleted_at"`
}

type DirectoryMutation struct {
	Seq       int64     `json:"seq"`
	Directory Directory `json:"directory"`
}

type FileMutation struct {
	Seq  int64 `json:"seq"`
	File File  `json:"file"`
}

type VersionMutation struct {
	Seq     int64   `json:"seq"`
	Version Version `json:"version"`
	File    File    `json:"file"`
	// SquashedVersionID is the version this one squashed, if any.
	SquashedVersionID *uuid.UUID `json:"squashed_version_id,omitempty"`
}

// ChildEntry is one item of a directory listing; exactly one of
// Directory and File is set.
type ChildEntry struct {
	Type      string     `json:"type"` // "directory" or "file"
	Directory *Directory `json:"directory,omitempty"`
	File      *File      `json:"file,omitempty"`
}

type ChildPage struct {
	Entries    []ChildEntry `json:"entries"`
	NextCursor *string      `json:"next_cursor"`
}

type VersionPage struct {
	Versions   []Version   `json:"versions"`
	Heads      []uuid.UUID `json:"heads"`
	NextCursor *string     `json:"next_cursor"`
}

// ── inputs ──

type CreateDirectoryInput struct {
	ID       uuid.UUID
	ParentID uuid.UUID
	Name     string
}

// UpdateItemInput is a rename and/or move. Nil fields are unchanged.
type UpdateItemInput struct {
	Name     *string
	ParentID *uuid.UUID
	IfMatch  *int64 // expected updated_seq
}

// RestoreInput optionally restores to a different place.
// TagChange removes and adds tags (PROTOCOL.md §19).
type TagChange struct {
	Add, Remove []string
}

// TagUsage is one tag used in a library and how many live items have
// it.
type TagUsage struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

type RestoreInput struct {
	ParentID *uuid.UUID
	Name     *string
}

type NewVersionInput struct {
	ID          uuid.UUID
	Size        int64
	ContentHash string
	Mtime       time.Time
	// Chunks is the content as a chunk list (PROTOCOL.md §13). Nil means
	// one chunk: the whole file, uploaded under ContentHash.
	Chunks []ChunkRef
}

// ChunkRef is one entry of a chunk list in a request.
type ChunkRef struct {
	Hash string
	Size int64
}

type CreateFileInput struct {
	ID       uuid.UUID
	ParentID uuid.UUID
	Name     string
	Version  NewVersionInput
}

type CreateVersionInput struct {
	NewVersionInput
	ParentVersionIDs []uuid.UUID
	// Squash asks to replace the single parent instead of adding to the
	// history, when the rules allow it (PROTOCOL.md §13.5).
	Squash bool
}

// ── sync ──

type SyncPlan struct {
	Mode           string `json:"mode"` // up_to_date, events or merkle
	HeadSeq        int64  `json:"head_seq"`
	RootHash       string `json:"root_hash"`
	MinRetainedSeq int64  `json:"min_retained_seq"`
}

// Event (openapi: Event). Payload is stored JSON, passed through as is.
type Event struct {
	Seq        int64           `json:"seq"`
	Type       string          `json:"type"`
	DeviceID   *uuid.UUID      `json:"device_id"`
	OccurredAt time.Time       `json:"occurred_at"`
	Payload    json.RawMessage `json:"payload"`
}

type EventPage struct {
	Events  []Event `json:"events"`
	HasMore bool    `json:"has_more"`
	HeadSeq int64   `json:"head_seq"`
}

type TreeRequest struct {
	ID            uuid.UUID
	EntriesCursor string
}

type TreeEntry struct {
	Type  string    `json:"type"` // "directory" or "file"
	ID    uuid.UUID `json:"id"`
	Name  string    `json:"name"`
	Hash  string    `json:"hash"`
	Heads []Version `json:"heads,omitempty"` // files only
}

type TreeNode struct {
	ID                uuid.UUID   `json:"id"`
	Hash              string      `json:"hash"`
	Deleted           bool        `json:"deleted"`
	Entries           []TreeEntry `json:"entries"`
	NextEntriesCursor *string     `json:"next_entries_cursor"`
}

type TreeResponse struct {
	HeadSeq     int64      `json:"head_seq"`
	Directories []TreeNode `json:"directories"`
}

// ── event payloads (openapi: *Payload) ──

type DirCreatedPayload struct {
	DirID    uuid.UUID `json:"dir_id"`
	ParentID uuid.UUID `json:"parent_id"`
	Name     string    `json:"name"`
}

type DirRenamedPayload struct {
	DirID   uuid.UUID `json:"dir_id"`
	OldName string    `json:"old_name"`
	NewName string    `json:"new_name"`
}

type DirMovedPayload struct {
	DirID       uuid.UUID `json:"dir_id"`
	OldParentID uuid.UUID `json:"old_parent_id"`
	NewParentID uuid.UUID `json:"new_parent_id"`
}

type DirDeletedPayload struct {
	DirID uuid.UUID `json:"dir_id"`
}

type DirRestoredPayload struct {
	DirID    uuid.UUID `json:"dir_id"`
	ParentID uuid.UUID `json:"parent_id"`
	Name     string    `json:"name"`
}

// DirTagsPayload is dir_tagged's and dir_untagged's: the tags added or
// removed.
type DirTagsPayload struct {
	DirID uuid.UUID `json:"dir_id"`
	Tags  []string  `json:"tags"`
}

type FileCreatedPayload struct {
	FileID   uuid.UUID `json:"file_id"`
	ParentID uuid.UUID `json:"parent_id"`
	Name     string    `json:"name"`
	Version  Version   `json:"version"`
}

type FileRenamedPayload struct {
	FileID  uuid.UUID `json:"file_id"`
	OldName string    `json:"old_name"`
	NewName string    `json:"new_name"`
}

type FileMovedPayload struct {
	FileID      uuid.UUID `json:"file_id"`
	OldParentID uuid.UUID `json:"old_parent_id"`
	NewParentID uuid.UUID `json:"new_parent_id"`
}

type FileDeletedPayload struct {
	FileID uuid.UUID `json:"file_id"`
}

// FileTagsPayload is file_tagged's and file_untagged's.
type FileTagsPayload struct {
	FileID uuid.UUID `json:"file_id"`
	Tags   []string  `json:"tags"`
}

type FileRestoredPayload struct {
	FileID   uuid.UUID `json:"file_id"`
	ParentID uuid.UUID `json:"parent_id"`
	Name     string    `json:"name"`
	Heads    []Version `json:"heads"`
}

type VersionCreatedPayload struct {
	FileID   uuid.UUID   `json:"file_id"`
	Version  Version     `json:"version"`
	Heads    []uuid.UUID `json:"heads"`
	Conflict bool        `json:"conflict"`
	// SquashedVersionID is the version this one replaced; clients drop
	// it from the history they show.
	SquashedVersionID *uuid.UUID `json:"squashed_version_id,omitempty"`
}

// VersionChunk is one entry of a version's chunk list (PROTOCOL.md §13).
type VersionChunk struct {
	Hash   string `json:"hash"`
	Size   int64  `json:"size"`
	Offset int64  `json:"offset"`
}

type VersionChunks struct {
	Chunks []VersionChunk `json:"chunks"`
}

// Blob is uploaded content (PROTOCOL.md §10).
type Blob struct {
	Hash string `json:"hash"`
	Size int64  `json:"size"`
}
