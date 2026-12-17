package dto

import (
	"time"

	"github.com/google/uuid"
)

// PathEntry (openapi: PathEntry) is one directory on the way to an item.
type PathEntry struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// Star (openapi: Star) is one of the caller's starred items. Exactly one
// of Directory and File is set, matching Type.
type Star struct {
	LibraryID uuid.UUID   `json:"library_id"`
	Type      string      `json:"type"` // "directory" or "file"
	Directory *Directory  `json:"directory,omitempty"`
	File      *File       `json:"file,omitempty"`
	Path      []PathEntry `json:"path"`
	StarredAt time.Time   `json:"starred_at"`
}

type StarPage struct {
	Stars      []Star  `json:"stars"`
	NextCursor *string `json:"next_cursor"`
}

// SearchResult (openapi: SearchResult) is one item a search found, with
// the directories from the root down to its parent. Exactly one of
// Directory and File is set, matching Type.
type SearchResult struct {
	LibraryID uuid.UUID   `json:"library_id"`
	Type      string      `json:"type"` // "directory" or "file"
	Directory *Directory  `json:"directory,omitempty"`
	File      *File       `json:"file,omitempty"`
	Path      []PathEntry `json:"path"`
	// Match is "content" when the words searched for are in the file's
	// text and not all in its name, with Snippet the text around them;
	// otherwise "name".
	Match   string  `json:"match"`
	Snippet *string `json:"snippet,omitempty"`
}

type SearchPage struct {
	Results    []SearchResult `json:"results"`
	NextCursor *string        `json:"next_cursor"`
}

// SearchInput is what to search for (PROTOCOL.md §20). At least one of
// Query, Tags, Type and Extension is set.
type SearchInput struct {
	Query     string
	Tags      []string
	Type      string // a file type, "folder", or ""
	Extension string
	LibraryID *uuid.UUID
	NamesOnly bool // don't look inside files
	Cursor    string
	Limit     int
}
