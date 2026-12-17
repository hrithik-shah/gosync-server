package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/config"
	"gosync/internal/models"
)

// Tags (PROTOCOL.md §19) are library data on the library itself, its
// directories and its files. Every member sees them; writers change the
// tags on directories and files, owners the library's. A change to an
// item's tags emits *_untagged then *_tagged events but changes no
// Merkle hash and no updated_seq.

// tagChange is a validated dto.TagChange.
type tagChange struct{ add, remove []string }

// parseTagChange checks and normalizes the tags in a change. A tag can't
// be both added and removed.
func parseTagChange(in dto.TagChange) (tagChange, error) {
	add, err := normalizeTags(in.Add, "add")
	if err != nil {
		return tagChange{}, err
	}
	remove, err := normalizeTags(in.Remove, "remove")
	if err != nil {
		return tagChange{}, err
	}
	for _, a := range add {
		if indexFold(remove, a) >= 0 {
			return tagChange{}, apperror.InvalidTag(fmt.Sprintf("%q is both added and removed", a)).
				WithDetail("field", "add").WithDetail("rule", "both")
		}
	}
	return tagChange{add: add, remove: remove}, nil
}

func normalizeTags(tags []string, field string) ([]string, error) {
	if len(tags) > config.MaxTags {
		return nil, apperror.InvalidTag(fmt.Sprintf("at most %d tags at once", config.MaxTags)).
			WithDetail("field", field).WithDetail("rule", "max_items")
	}
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		n, err := normalizeTag(t, field)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

// normalizeTag trims a tag and puts it in NFC, then checks it: 1–64
// bytes of UTF-8 with no control characters or commas. Unlike an item's
// name a tag is normalized rather than rejected: it's never a path, and
// responses say how it was stored.
func normalizeTag(tag, field string) (string, error) {
	invalid := func(msg, rule string) (string, error) {
		return "", apperror.InvalidTag(msg).WithDetail("field", field).WithDetail("rule", rule)
	}
	if !utf8.ValidString(tag) {
		return invalid("tags must be valid UTF-8", "utf8")
	}
	t := norm.NFC.String(strings.TrimSpace(tag))
	switch {
	case t == "":
		return invalid("tags must not be empty", "required")
	case len(t) > config.MaxTagBytes:
		return invalid(fmt.Sprintf("tags must be at most %d bytes", config.MaxTagBytes), "max_bytes")
	case strings.IndexFunc(t, unicode.IsControl) >= 0 || strings.Contains(t, ","):
		return invalid("tags must not contain commas or control characters", "chars")
	}
	return t, nil
}

// indexFold is the index of the tag equal to t when case is ignored, or
// -1.
func indexFold(tags []string, t string) int {
	return slices.IndexFunc(tags, func(s string) bool { return strings.EqualFold(s, t) })
}

// tagTarget is what a tag is on: a directory, a file, or (with neither)
// the library.
type tagTarget struct {
	libraryID     uuid.UUID
	dirID, fileID *uuid.UUID
}

func (t tagTarget) where() (string, []any) {
	switch {
	case t.fileID != nil:
		return "file_id = ?", []any{*t.fileID}
	case t.dirID != nil:
		return "directory_id = ?", []any{*t.dirID}
	default:
		return "library_id = ? AND directory_id IS NULL AND file_id IS NULL", []any{t.libraryID}
	}
}

// applyTags changes the target's tags and returns the ones it removed
// and added, as stored. Tags are matched without regard to case: adding
// one the target has in any case changes nothing. A tag new to a
// directory or file takes the spelling the library already uses, if any.
// The caller holds the library's lock.
func applyTags(tx *gorm.DB, t tagTarget, c tagChange) (removed, added []string, err error) {
	where, args := t.where()
	var current []string
	if err := tx.Raw(`SELECT name FROM tags WHERE `+where+` ORDER BY id`, args...).Scan(&current).Error; err != nil {
		return nil, nil, err
	}
	for _, r := range c.remove {
		if i := indexFold(current, r); i >= 0 {
			removed = append(removed, current[i])
			current = slices.Delete(current, i, i+1)
		}
	}
	for _, a := range c.add {
		if indexFold(current, a) >= 0 {
			continue
		}
		if len(current) >= config.MaxTags {
			return nil, nil, apperror.InvalidTag(fmt.Sprintf("at most %d tags on one item", config.MaxTags)).
				WithDetail("field", "add").WithDetail("rule", "max_tags")
		}
		if t.dirID != nil || t.fileID != nil {
			if a, err = librarySpelling(tx, t.libraryID, a); err != nil {
				return nil, nil, err
			}
		}
		added = append(added, a)
		current = append(current, a)
	}

	if len(removed) > 0 {
		if err := tx.Exec(`DELETE FROM tags WHERE `+where+` AND name IN ?`, append(args, removed)...).Error; err != nil {
			return nil, nil, err
		}
	}
	for _, a := range added {
		if err := tx.Exec(`INSERT INTO tags (library_id, directory_id, file_id, name) VALUES (?, ?, ?, ?)`,
			t.libraryID, t.dirID, t.fileID, a).Error; err != nil {
			return nil, nil, err
		}
	}
	return removed, added, nil
}

// librarySpelling returns how the library's directories and files
// already spell tag, ignoring case, or tag itself if none has it.
func librarySpelling(tx *gorm.DB, libraryID uuid.UUID, tag string) (string, error) {
	var names []string
	err := tx.Raw(`
		SELECT name FROM tags
		WHERE library_id = ? AND lower(name) = lower(?) AND (directory_id IS NOT NULL OR file_id IS NOT NULL)
		ORDER BY id LIMIT 10`, libraryID, tag).Scan(&names).Error
	if err != nil {
		return "", err
	}
	// lower() may fold case differently from Go; keep only real matches.
	if i := indexFold(names, tag); i >= 0 {
		return names[i], nil
	}
	return tag, nil
}

// changeTags applies c to a directory or file and records what changed:
// an *_untagged event for the tags removed, then a *_tagged one for the
// tags added. It returns the highest seq written, or 0 if nothing
// changed.
func (w *libraryTx) changeTags(t tagTarget, c tagChange) (int64, error) {
	removed, added, err := applyTags(w.tx, t, c)
	if err != nil {
		return 0, err
	}
	var seq int64
	record := func(dirType, fileType models.EventType, tags []string) error {
		if len(tags) == 0 {
			return nil
		}
		seq = w.nextSeq()
		if t.fileID != nil {
			return w.record(seq, fileType, fileTarget(*t.fileID), dto.FileTagsPayload{FileID: *t.fileID, Tags: tags})
		}
		return w.record(seq, dirType, dirTarget(*t.dirID), dto.DirTagsPayload{DirID: *t.dirID, Tags: tags})
	}
	if err := record(models.EventDirUntagged, models.EventFileUntagged, removed); err != nil {
		return 0, err
	}
	if err := record(models.EventDirTagged, models.EventFileTagged, added); err != nil {
		return 0, err
	}
	return seq, nil
}

// ChangeTags removes and adds tags on a directory. The root can't be
// tagged: its tags would be the library's.
func (s *DirectoryService) ChangeTags(ctx context.Context, libraryID, deviceID, id uuid.UUID, in dto.TagChange) (dto.DirectoryMutation, error) {
	change, err := parseTagChange(in)
	if err != nil {
		return dto.DirectoryMutation{}, err
	}
	var out dto.DirectoryMutation
	err = s.store.write(ctx, libraryID, &deviceID, func(w *libraryTx) error {
		d, err := loadDirectory(w.tx, libraryID, id)
		if err != nil {
			return err
		}
		if d == nil {
			return apperror.NotFound("directory not found")
		}
		if d.ParentID == nil {
			return apperror.InvalidTarget("the root directory can't be tagged; tag the library instead")
		}
		if d.DeletedAt != nil {
			return apperror.DirectoryDeleted()
		}
		seq, err := w.changeTags(tagTarget{libraryID: libraryID, dirID: &id}, change)
		if err != nil {
			return err
		}
		out.Seq = max(seq, d.UpdatedSeq)
		w.after(func() error { return loadDirectoryInto(w, id, &out.Directory) })
		return nil
	})
	return out, err
}

// ChangeTags removes and adds tags on a file.
func (s *FileService) ChangeTags(ctx context.Context, libraryID, deviceID, id uuid.UUID, in dto.TagChange) (dto.FileMutation, error) {
	change, err := parseTagChange(in)
	if err != nil {
		return dto.FileMutation{}, err
	}
	var out dto.FileMutation
	err = s.store.write(ctx, libraryID, &deviceID, func(w *libraryTx) error {
		f, err := loadFileRow(w.tx, libraryID, id)
		if err != nil {
			return err
		}
		if f == nil {
			return apperror.NotFound("file not found")
		}
		if f.DeletedAt != nil {
			return apperror.FileDeleted()
		}
		seq, err := w.changeTags(tagTarget{libraryID: libraryID, fileID: &id}, change)
		if err != nil {
			return err
		}
		out.Seq = max(seq, f.UpdatedSeq)
		w.after(func() error { return loadFileInto(w, id, &out.File) })
		return nil
	})
	return out, err
}

// ChangeTags removes and adds tags on the library itself. The caller
// must be an owner (the route checks). It emits no event: like the
// library's name, its tags are in GET /libraries.
func (s *LibraryService) ChangeTags(ctx context.Context, userID, libraryID uuid.UUID, in dto.TagChange) (dto.Library, error) {
	change, err := parseTagChange(in)
	if err != nil {
		return dto.Library{}, err
	}
	var out dto.Library
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The library's lock serializes changes to its tags.
		if err := tx.Exec(`SELECT 1 FROM libraries WHERE id = ? FOR UPDATE`, libraryID).Error; err != nil {
			return err
		}
		if _, _, err := applyTags(tx, tagTarget{libraryID: libraryID}, change); err != nil {
			return err
		}
		out, err = s.get(tx, userID, libraryID)
		return err
	})
	if err != nil {
		return dto.Library{}, wrapInternal(err, "failed to change the library's tags")
	}
	return out, nil
}

// ItemTags lists the tags on the library's live directories and files,
// with how many have each: most used first, then by name.
func (s *LibraryService) ItemTags(ctx context.Context, libraryID uuid.UUID) ([]dto.TagUsage, error) {
	out := []dto.TagUsage{}
	err := s.db.WithContext(ctx).Raw(`
		SELECT t.name, count(*) AS count
		FROM tags t
		LEFT JOIN directories d ON d.id = t.directory_id
		LEFT JOIN files f ON f.id = t.file_id
		WHERE t.library_id = ? AND (t.directory_id IS NOT NULL OR t.file_id IS NOT NULL)
		  AND d.deleted_at IS NULL AND f.deleted_at IS NULL
		GROUP BY t.name
		ORDER BY count(*) DESC, lower(t.name), t.name COLLATE "C"`, libraryID).Scan(&out).Error
	if err != nil {
		return nil, apperror.Internal("failed to list tags", err)
	}
	return out, nil
}

// ── loading ──

// tagsOn loads the tags on many items in one query, each list in the
// order the tags were added. column is "directory_id", "file_id" or
// "library_id" (the library's own tags).
func tagsOn(db *gorm.DB, column string, ids []uuid.UUID) (map[uuid.UUID][]string, error) {
	out := make(map[uuid.UUID][]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	only := ""
	if column == "library_id" {
		only = " AND directory_id IS NULL AND file_id IS NULL"
	}
	var rows []struct {
		Item uuid.UUID
		Name string
	}
	err := db.Raw(`SELECT `+column+` AS item, name FROM tags WHERE `+column+` IN ?`+only+` ORDER BY id`, ids).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.Item] = append(out[r.Item], r.Name)
	}
	return out, nil
}

// orEmpty keeps an untagged item's tags an empty list, never null.
func orEmpty(tags []string) []string {
	if tags == nil {
		return []string{}
	}
	return tags
}

// directoriesToDTO converts directory rows, loading their tags in one
// query.
func directoriesToDTO(db *gorm.DB, rows []models.Directory) ([]dto.Directory, error) {
	ids := make([]uuid.UUID, len(rows))
	for i, d := range rows {
		ids[i] = d.ID
	}
	tags, err := tagsOn(db, "directory_id", ids)
	if err != nil {
		return nil, err
	}
	out := make([]dto.Directory, len(rows))
	for i := range rows {
		out[i] = toDirectoryDTO(&rows[i])
		out[i].Tags = orEmpty(tags[rows[i].ID])
	}
	return out, nil
}

// directoryDTO converts one directory row with its tags.
func directoryDTO(db *gorm.DB, d *models.Directory) (dto.Directory, error) {
	out, err := directoriesToDTO(db, []models.Directory{*d})
	if err != nil {
		return dto.Directory{}, err
	}
	return out[0], nil
}

// withLibraryTags fills in the libraries' own tags.
func withLibraryTags(db *gorm.DB, libs []dto.Library) error {
	ids := make([]uuid.UUID, len(libs))
	for i, l := range libs {
		ids[i] = l.ID
	}
	tags, err := tagsOn(db, "library_id", ids)
	if err != nil {
		return err
	}
	for i := range libs {
		libs[i].Tags = orEmpty(tags[libs[i].ID])
	}
	return nil
}
