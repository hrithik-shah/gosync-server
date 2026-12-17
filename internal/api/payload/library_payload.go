package payload

import (
	"time"

	"gosync/internal/api/dto"
)

type UserSummary struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

type LibraryInfo struct {
	ID              string      `json:"id"`
	Name            string      `json:"name"`
	RootDirectoryID string      `json:"root_directory_id"`
	Role            string      `json:"role"`
	HeadSeq         int64       `json:"head_seq"`
	MinRetainedSeq  int64       `json:"min_retained_seq"`
	RootHash        string      `json:"root_hash"`
	BytesUsed       int64       `json:"bytes_used"`
	QuotaBytes      int64       `json:"quota_bytes"`
	Size            int64       `json:"size"`
	FileCount       int64       `json:"file_count"`
	Owner           UserSummary `json:"owner"`
	MemberCount     int64       `json:"member_count"`
	Tags            []string    `json:"tags"`
	CreatedAt       time.Time   `json:"created_at"`
}

type ListLibrariesResponse struct {
	Libraries []LibraryInfo `json:"libraries"`
}

// CreateLibraryRequest is POST /libraries. The service trims the name
// and checks it further (PROTOCOL.md §16).
type CreateLibraryRequest struct {
	Name string `json:"name" validate:"required,max=255"`
}

// UpdateLibraryRequest is PATCH /libraries/{library_id}.
// TagChangeRequest changes the tags on a library, directory or file
// (PROTOCOL.md §19). The service checks the tags themselves.
type TagChangeRequest struct {
	Add    []string `json:"add" validate:"omitempty,max=32"`
	Remove []string `json:"remove" validate:"omitempty,max=32"`
}

type ItemTagsResponse struct {
	Tags []dto.TagUsage `json:"tags"`
}

type UpdateLibraryRequest struct {
	Name string `json:"name" validate:"required,max=255"`
}

type Member struct {
	User      UserSummary `json:"user"`
	Role      string      `json:"role"`
	CreatedAt time.Time   `json:"created_at"`
}

type ListMembersResponse struct {
	Members []Member `json:"members"`
}

// AddMemberRequest is POST /libraries/{library_id}/members.
type AddMemberRequest struct {
	Email string `json:"email" validate:"required,email,max=254"`
	Role  string `json:"role" validate:"required,oneof=owner writer reader"`
}

// UpdateMemberRequest is PATCH /libraries/{library_id}/members/{user_id}.
type UpdateMemberRequest struct {
	Role string `json:"role" validate:"required,oneof=owner writer reader"`
}

func fromUser(u dto.UserSummary) UserSummary {
	return UserSummary{ID: u.ID.String(), Name: u.Name, Email: u.Email}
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
		Size:            l.Size,
		FileCount:       l.FileCount,
		Owner:           fromUser(l.Owner),
		MemberCount:     l.MemberCount,
		Tags:            l.Tags,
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

func FromMember(m dto.Member) Member {
	return Member{User: fromUser(m.User), Role: string(m.Role), CreatedAt: m.CreatedAt}
}

func FromMembers(ms []dto.Member) []Member {
	out := make([]Member, len(ms))
	for i, m := range ms {
		out[i] = FromMember(m)
	}
	return out
}
