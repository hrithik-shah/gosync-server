package service

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/models"
)

type LibraryService struct {
	db    *gorm.DB
	quota int64
}

// NewLibraryService reports quota as every library's quota_bytes (0 =
// unlimited).
func NewLibraryService(db *gorm.DB, quota int64) *LibraryService {
	return &LibraryService{db: db, quota: quota}
}

type libraryRow struct {
	ID              uuid.UUID
	Name            string
	EventSeq        int64
	MinRetainedSeq  int64
	CreatedAt       time.Time
	Role            models.Role
	RootDirectoryID uuid.UUID
	RootHash        string
	BytesUsed       int64
}

// The library's root hash is its root directory's Merkle hash.
const libraryQuery = `
SELECT l.id, l.name, l.event_seq, l.min_retained_seq, l.bytes_used, l.created_at,
       m.role, d.id AS root_directory_id, d.merkle_hash AS root_hash
FROM libraries l
JOIN library_members m ON m.library_id = l.id AND m.user_id = @user
JOIN directories d ON d.library_id = l.id AND d.parent_id IS NULL`

// List returns the libraries the user is a member of, oldest first.
func (s *LibraryService) List(ctx context.Context, userID uuid.UUID) ([]dto.Library, error) {
	var rows []libraryRow
	err := s.db.WithContext(ctx).
		Raw(libraryQuery+` ORDER BY l.created_at, l.id`, map[string]any{"user": userID}).
		Scan(&rows).Error
	if err != nil {
		return nil, apperror.Internal("failed to list libraries", err)
	}

	out := make([]dto.Library, len(rows))
	for i, r := range rows {
		out[i] = r.toDTO(s.quota)
	}
	return out, nil
}

// Get returns one library. A library the user isn't a member of is
// reported as not found, so its existence isn't revealed.
func (s *LibraryService) Get(ctx context.Context, userID, libraryID uuid.UUID) (dto.Library, error) {
	var rows []libraryRow
	err := s.db.WithContext(ctx).
		Raw(libraryQuery+` WHERE l.id = @library`, map[string]any{"user": userID, "library": libraryID}).
		Scan(&rows).Error
	if err != nil {
		return dto.Library{}, apperror.Internal("failed to get library", err)
	}
	if len(rows) == 0 {
		return dto.Library{}, apperror.NotFound("library not found")
	}
	return rows[0].toDTO(s.quota), nil
}

// LibraryRole returns the user's role in the library, or a not-found
// error if they have none. It implements middleware.LibraryAuthorizer.
func (s *LibraryService) LibraryRole(ctx context.Context, userID, libraryID uuid.UUID) (models.Role, error) {
	var member models.LibraryMember
	err := s.db.WithContext(ctx).
		Where("library_id = ? AND user_id = ?", libraryID, userID).
		Limit(1).Find(&member).Error
	if err != nil {
		return "", apperror.Internal("failed to look up library membership", err)
	}
	if member.Role == "" {
		return "", apperror.NotFound("library not found")
	}
	return member.Role, nil
}

func (r libraryRow) toDTO(quota int64) dto.Library {
	return dto.Library{
		ID:              r.ID,
		Name:            r.Name,
		RootDirectoryID: r.RootDirectoryID,
		Role:            r.Role,
		HeadSeq:         r.EventSeq,
		MinRetainedSeq:  r.MinRetainedSeq,
		RootHash:        r.RootHash,
		BytesUsed:       r.BytesUsed,
		QuotaBytes:      quota,
		CreatedAt:       r.CreatedAt.UTC(),
	}
}
