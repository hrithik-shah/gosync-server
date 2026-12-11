package payload

import (
	"time"

	"gosync/internal/api/dto"
)

type LibraryInfo struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	RootDirectoryID string    `json:"root_directory_id"`
	Role            string    `json:"role"`
	HeadSeq         int64     `json:"head_seq"`
	MinRetainedSeq  int64     `json:"min_retained_seq"`
	RootHash        string    `json:"root_hash"`
	BytesUsed       int64     `json:"bytes_used"`
	QuotaBytes      int64     `json:"quota_bytes"`
	CreatedAt       time.Time `json:"created_at"`
}

type ListLibrariesResponse struct {
	Libraries []LibraryInfo `json:"libraries"`
}

func FromLibrary(l dto.Library) LibraryInfo {
	return LibraryInfo{
		ID:              l.ID.String(),
		Name:            l.Name,
		RootDirectoryID: l.RootDirectoryID.String(),
		Role:            string(l.Role),
		HeadSeq:         l.HeadSeq,
		MinRetainedSeq:  l.MinRetainedSeq,
		RootHash:        l.RootHash,
		BytesUsed:       l.BytesUsed,
		QuotaBytes:      l.QuotaBytes,
		CreatedAt:       l.CreatedAt,
	}
}

func FromLibraries(ls []dto.Library) []LibraryInfo {
	out := make([]LibraryInfo, len(ls))
	for i, l := range ls {
		out[i] = FromLibrary(l)
	}
	return out
}
