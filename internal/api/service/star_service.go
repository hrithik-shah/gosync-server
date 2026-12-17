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

// StarKind is what a star points at.
type StarKind string

const (
	StarDirectory StarKind = "directory"
	StarFile      StarKind = "file"
)

func (k StarKind) table() string {
	if k == StarDirectory {
		return "directories"
	}
	return "files"
}

func (k StarKind) column() string {
	if k == StarDirectory {
		return "directory_id"
	}
	return "file_id"
}

// StarService keeps each user's starred files and directories
// (PROTOCOL.md §12). Stars are the user's own, not library data: they
// write no events and touch no Merkle hashes, so they don't take the
// library lock.
type StarService struct {
	db *gorm.DB
}

func NewStarService(db *gorm.DB) *StarService {
	return &StarService{db: db}
}

// Star stars an item in the library for the user. Starring it again does
// nothing. A deleted item can be starred: it's listed once restored.
func (s *StarService) Star(ctx context.Context, userID, libraryID uuid.UUID, kind StarKind, id uuid.UUID) error {
	db := s.db.WithContext(ctx)
	var n int64
	err := db.Raw(`SELECT count(*) FROM `+kind.table()+` WHERE id = ? AND library_id = ?`, id, libraryID).Scan(&n).Error
	if err != nil {
		return apperror.Internal("failed to look up "+string(kind), err)
	}
	if n == 0 {
		return apperror.NotFound(string(kind) + " not found")
	}
	// A concurrent purge of the item makes the foreign key fail; that
	// reads as not found too.
	err = db.Exec(`INSERT INTO stars (user_id, library_id, `+kind.column()+`) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`,
		userID, libraryID, id).Error
	if err != nil {
		return apperror.Internal("failed to star "+string(kind), err)
	}
	return nil
}

// Unstar removes the user's star from an item, if it has one.
func (s *StarService) Unstar(ctx context.Context, userID, libraryID uuid.UUID, kind StarKind, id uuid.UUID) error {
	err := s.db.WithContext(ctx).
		Exec(`DELETE FROM stars WHERE user_id = ? AND library_id = ? AND `+kind.column()+` = ?`, userID, libraryID, id).Error
	if err != nil {
		return apperror.Internal("failed to unstar "+string(kind), err)
	}
	return nil
}

type starCursor struct {
	Before int64 `json:"b"`
}

type starRow struct {
	ID          int64
	LibraryID   uuid.UUID
	DirectoryID *uuid.UUID
	FileID      *uuid.UUID
	CreatedAt   time.Time
}

// List returns the user's stars, newest first, in the libraries they're
// still a member of (or only in libraryID, if given). Stars on deleted
// items are left out.
func (s *StarService) List(ctx context.Context, userID uuid.UUID, libraryID *uuid.UUID, cursor string, limit int) (dto.StarPage, error) {
	db := s.db.WithContext(ctx)
	args := map[string]any{"user": userID, "limit": limit + 1}
	where := ""
	if libraryID != nil {
		where += ` AND s.library_id = @lib`
		args["lib"] = *libraryID
	}
	if cursor != "" {
		var c starCursor
		if err := decodeCursor(cursor, &c); err != nil {
			return dto.StarPage{}, err
		}
		where += ` AND s.id < @before`
		args["before"] = c.Before
	}
	var rows []starRow
	err := db.Raw(`
		SELECT s.id, s.library_id, s.directory_id, s.file_id, s.created_at
		FROM stars s
		JOIN library_members m ON m.library_id = s.library_id AND m.user_id = s.user_id
		LEFT JOIN directories d ON d.id = s.directory_id
		LEFT JOIN files f ON f.id = s.file_id
		WHERE s.user_id = @user AND COALESCE(d.deleted_at, f.deleted_at) IS NULL`+where+`
		ORDER BY s.id DESC
		LIMIT @limit`, args).Scan(&rows).Error
	if err != nil {
		return dto.StarPage{}, apperror.Internal("failed to list stars", err)
	}

	page := dto.StarPage{Stars: []dto.Star{}}
	if len(rows) > limit {
		rows = rows[:limit]
		page.NextCursor = encodeCursor(starCursor{Before: rows[len(rows)-1].ID})
	}
	if len(rows) == 0 {
		return page, nil
	}

	var dirIDs, fileIDs []uuid.UUID
	for _, r := range rows {
		if r.DirectoryID != nil {
			dirIDs = append(dirIDs, *r.DirectoryID)
		} else {
			fileIDs = append(fileIDs, *r.FileID)
		}
	}
	dirs := map[uuid.UUID]dto.Directory{}
	if len(dirIDs) > 0 {
		var ds []models.Directory
		if err := db.Raw(`SELECT * FROM directories WHERE id IN ?`, dirIDs).Scan(&ds).Error; err != nil {
			return dto.StarPage{}, apperror.Internal("failed to load directories", err)
		}
		converted, err := directoriesToDTO(db, ds)
		if err != nil {
			return dto.StarPage{}, apperror.Internal("failed to load directories", err)
		}
		for _, d := range converted {
			dirs[d.ID] = d
		}
	}
	files := map[uuid.UUID]dto.File{}
	if len(fileIDs) > 0 {
		var fs []models.File
		if err := db.Raw(`SELECT * FROM files WHERE id IN ?`, fileIDs).Scan(&fs).Error; err != nil {
			return dto.StarPage{}, apperror.Internal("failed to load files", err)
		}
		converted, err := filesToDTO(db, fs)
		if err != nil {
			return dto.StarPage{}, apperror.Internal("failed to load files", err)
		}
		for _, f := range converted {
			files[f.ID] = f
		}
	}

	// Every item's ancestors, in one query.
	var parents []uuid.UUID
	for _, d := range dirs {
		if d.ParentID != nil {
			parents = append(parents, *d.ParentID)
		}
	}
	for _, f := range files {
		parents = append(parents, f.ParentID)
	}
	ancestors, err := loadAncestors(db, parents)
	if err != nil {
		return dto.StarPage{}, apperror.Internal("failed to load star paths", err)
	}

	for _, r := range rows {
		star := dto.Star{LibraryID: r.LibraryID, StarredAt: r.CreatedAt.UTC()}
		var parent *uuid.UUID
		if r.DirectoryID != nil {
			d := dirs[*r.DirectoryID]
			star.Type, star.Directory, parent = string(StarDirectory), &d, d.ParentID
		} else {
			f := files[*r.FileID]
			star.Type, star.File, parent = string(StarFile), &f, &f.ParentID
		}
		star.Path = pathTo(ancestors, parent)
		page.Stars = append(page.Stars, star)
	}
	return page, nil
}

type ancestorRow struct {
	ID       uuid.UUID
	ParentID *uuid.UUID
	Name     string
}

// loadAncestors returns the given directories and all their ancestors.
func loadAncestors(db *gorm.DB, ids []uuid.UUID) (map[uuid.UUID]ancestorRow, error) {
	out := map[uuid.UUID]ancestorRow{}
	if len(ids) == 0 {
		return out, nil
	}
	var rows []ancestorRow
	err := db.Raw(`
		WITH RECURSIVE anc AS (
			SELECT id, parent_id, name FROM directories WHERE id IN ?
			UNION
			SELECT d.id, d.parent_id, d.name FROM directories d JOIN anc ON d.id = anc.parent_id
		)
		SELECT id, parent_id, name FROM anc`, ids).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ID] = r
	}
	return out, nil
}

// pathTo lists the directories from the root down to dir, inclusive.
func pathTo(ancestors map[uuid.UUID]ancestorRow, dir *uuid.UUID) []dto.PathEntry {
	path := []dto.PathEntry{}
	for id := dir; id != nil; {
		a, ok := ancestors[*id]
		if !ok {
			break
		}
		path = append(path, dto.PathEntry{ID: a.ID, Name: a.Name})
		id = a.ParentID
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	return path
}
