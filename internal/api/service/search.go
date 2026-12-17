package service

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/config"
	"gosync/internal/models"
)

// SearchService finds the caller's directories and files by name, tag
// and file type, across the libraries they're a member of (PROTOCOL.md
// §20). It reads only: no events, no locks.
type SearchService struct {
	db *gorm.DB
}

func NewSearchService(db *gorm.DB) *SearchService {
	return &SearchService{db: db}
}

// FileTypes maps each file type search knows to the extensions it
// covers. "folder" is a type too: directories only.
var FileTypes = map[string][]string{
	"document":     {"doc", "docx", "odt", "rtf", "pages", "epub", "wpd"},
	"pdf":          {"pdf"},
	"spreadsheet":  {"xls", "xlsx", "xlsm", "ods", "csv", "tsv", "numbers"},
	"presentation": {"ppt", "pptx", "odp", "key"},
	"image": {"jpg", "jpeg", "png", "gif", "webp", "heic", "heif", "avif", "bmp", "tif", "tiff", "svg", "ico",
		"raw", "dng", "cr2", "cr3", "nef", "arw", "orf", "rw2", "psd"},
	"video":   {"mp4", "m4v", "mov", "avi", "mkv", "webm", "wmv", "flv", "mpg", "mpeg", "3gp", "mts", "m2ts"},
	"audio":   {"mp3", "m4a", "aac", "wav", "flac", "ogg", "oga", "opus", "aif", "aiff", "wma", "alac", "mid", "midi"},
	"archive": {"zip", "tar", "gz", "tgz", "bz2", "xz", "zst", "7z", "rar", "dmg", "iso"},
	"text":    {"txt", "md", "markdown", "rst", "log", "org", "tex"},
	"code": {"go", "js", "mjs", "cjs", "ts", "tsx", "jsx", "py", "rb", "java", "kt", "kts", "swift", "c", "h", "cc",
		"cpp", "hpp", "cs", "rs", "php", "sh", "bash", "zsh", "fish", "ps1", "sql", "json", "yaml", "yml", "toml",
		"xml", "html", "htm", "css", "scss", "sass", "less", "vue", "svelte", "lua", "pl", "r", "scala", "dart",
		"ex", "exs", "erl", "hs", "ml", "clj", "gradle", "ini", "cfg", "conf", "env", "dockerfile", "makefile"},
}

// TypeFolder searches directories only.
const TypeFolder = "folder"

// extensionOf is a file's extension in SQL, lowercased. It must stay the
// expression of the files_extension index (migration 00013).
func extensionOf(name string) string {
	return `lower(substring(` + name + ` FROM '.\.([^.]+)$'))`
}

// likeEscaper makes a word match itself in LIKE: % and _ are wildcards,
// and \ escapes them.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

type searchQuery struct {
	words     []string // lowercased; each must be in the name
	query     string   // the whole query, for ranking
	tags      []string
	exts      []string // nil: any
	dirs      bool     // search directories
	files     bool     // search files
	libraryID *uuid.UUID
	offset    int
	limit     int
}

type searchCursor struct {
	Offset int `json:"o"`
}

// parseSearch checks a search. Name words match anywhere in a name,
// without regard to case; one of them needs 3 characters or more, so the
// name index can serve it.
func parseSearch(in dto.SearchInput) (searchQuery, error) {
	bad := func(field, rule, msg string) error {
		return apperror.BadRequest(msg).WithDetail("field", field).WithDetail("rule", rule)
	}
	q := searchQuery{query: strings.TrimSpace(in.Query), libraryID: in.LibraryID, limit: in.Limit, dirs: true, files: true}
	if len(q.query) > config.MaxSearchQueryBytes {
		return q, bad("q", "max_length", fmt.Sprintf("q must be at most %d bytes", config.MaxSearchQueryBytes))
	}
	if !utf8.ValidString(q.query) {
		return q, bad("q", "utf8", "q must be valid UTF-8")
	}
	q.words = strings.Fields(strings.ToLower(q.query))
	if len(q.words) > 0 && !slices.ContainsFunc(q.words, func(w string) bool { return utf8.RuneCountInString(w) >= 3 }) {
		return q, bad("q", "min_length", "search for a word of at least 3 characters")
	}

	if len(in.Tags) > config.MaxSearchTags {
		return q, bad("tag", "max_items", fmt.Sprintf("at most %d tags", config.MaxSearchTags))
	}
	for _, t := range in.Tags {
		n, err := normalizeTag(t, "tag")
		if err != nil {
			return q, err
		}
		q.tags = append(q.tags, n)
	}

	switch typ := in.Type; {
	case typ == "":
	case typ == TypeFolder:
		q.files = false
	case FileTypes[typ] != nil:
		q.dirs, q.exts = false, FileTypes[typ]
	default:
		return q, bad("type", "enum", fmt.Sprintf("unknown type %q", typ))
	}
	if in.Extension != "" {
		ext := strings.ToLower(strings.TrimPrefix(in.Extension, "."))
		if ext == "" || len(ext) > 32 || strings.ContainsAny(ext, "./\x00") || !utf8.ValidString(ext) {
			return q, bad("ext", "format", "ext must be an extension, like pdf")
		}
		if q.exts != nil && !slices.Contains(q.exts, ext) {
			q.files = false // that extension isn't of that type: nothing matches
		}
		q.dirs, q.exts = false, []string{ext}
	}

	if len(q.words) == 0 && len(q.tags) == 0 && in.Type == "" && in.Extension == "" {
		return q, bad("q", "required", "search for a name, a tag or a type")
	}
	if in.Cursor != "" {
		var c searchCursor
		if err := decodeCursor(in.Cursor, &c); err != nil {
			return q, err
		}
		if c.Offset < 0 || c.Offset >= config.MaxSearchResults {
			return q, bad("cursor", "format", "invalid cursor")
		}
		q.offset = c.Offset
	}
	return q, nil
}

// branch is one half of the search: directories or files.
func (q searchQuery) branch(kind, table, alias, tagColumn string) string {
	var b strings.Builder
	rank := "0"
	if len(q.words) > 0 {
		// An exact name first, then names that start with the query, then
		// by how closely a part of the name matches it.
		rank = fmt.Sprintf(`(CASE WHEN lower(%[1]s.name) = lower(@query) THEN 3 WHEN %[1]s.name ILIKE @prefix THEN 2 ELSE 1 END
			+ word_similarity(@query, %[1]s.name))`, alias)
	}
	fmt.Fprintf(&b, `SELECT '%s' AS kind, %s.id, %s.name, %s AS rank FROM %s %s
		WHERE %s.deleted_at IS NULL
		  AND %s.library_id IN (SELECT library_id FROM library_members WHERE user_id = @user)`,
		kind, alias, alias, rank, table, alias, alias, alias)
	if q.libraryID != nil {
		fmt.Fprintf(&b, ` AND %s.library_id = @library`, alias)
	}
	if kind == "directory" {
		b.WriteString(` AND d.parent_id IS NOT NULL`) // the root is the library
	}
	for i := range q.words {
		fmt.Fprintf(&b, ` AND %s.name ILIKE @w%d`, alias, i)
	}
	for i := range q.tags {
		fmt.Fprintf(&b, ` AND EXISTS (SELECT 1 FROM tags t WHERE t.%s = %s.id AND lower(t.name) = lower(@t%d))`, tagColumn, alias, i)
	}
	if kind == "file" && q.exts != nil {
		fmt.Fprintf(&b, ` AND %s IN @exts`, extensionOf(alias+".name"))
	}
	return b.String()
}

type searchRow struct {
	Kind string
	ID   uuid.UUID
}

// Search finds live directories and files in the user's libraries: the
// best matches for the name first, then by name without regard to case.
func (s *SearchService) Search(ctx context.Context, userID uuid.UUID, in dto.SearchInput) (dto.SearchPage, error) {
	q, err := parseSearch(in)
	if err != nil {
		return dto.SearchPage{}, err
	}
	page := dto.SearchPage{Results: []dto.SearchResult{}}
	if !q.dirs && !q.files {
		return page, nil
	}

	args := map[string]any{"user": userID, "query": q.query, "prefix": likeEscaper.Replace(q.query) + "%",
		"exts": q.exts, "offset": q.offset, "limit": q.limit + 1}
	if q.libraryID != nil {
		args["library"] = *q.libraryID
	}
	for i, w := range q.words {
		args[fmt.Sprintf("w%d", i)] = "%" + likeEscaper.Replace(w) + "%"
	}
	for i, t := range q.tags {
		args[fmt.Sprintf("t%d", i)] = t
	}
	var branches []string
	if q.dirs {
		branches = append(branches, q.branch("directory", "directories", "d", "directory_id"))
	}
	if q.files {
		branches = append(branches, q.branch("file", "files", "f", "file_id"))
	}

	// One snapshot, so the items found are the items loaded.
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rows []searchRow
		err := tx.Raw(`SELECT kind, id FROM (`+strings.Join(branches, " UNION ALL ")+`) r
			ORDER BY rank DESC, lower(name) COLLATE "C", name COLLATE "C", kind, id
			OFFSET @offset LIMIT @limit`, args).Scan(&rows).Error
		if err != nil {
			return err
		}
		if len(rows) > q.limit {
			rows = rows[:q.limit]
			if next := q.offset + q.limit; next < config.MaxSearchResults {
				page.NextCursor = encodeCursor(searchCursor{Offset: next})
			}
		}
		page.Results, err = searchResults(tx, rows)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return dto.SearchPage{}, wrapInternal(err, "failed to search")
	}
	return page, nil
}

// searchResults loads what the search found, in its order, with paths.
func searchResults(db *gorm.DB, rows []searchRow) ([]dto.SearchResult, error) {
	var dirIDs, fileIDs []uuid.UUID
	for _, r := range rows {
		if r.Kind == "directory" {
			dirIDs = append(dirIDs, r.ID)
		} else {
			fileIDs = append(fileIDs, r.ID)
		}
	}
	dirs := map[uuid.UUID]dto.Directory{}
	if len(dirIDs) > 0 {
		var ds []models.Directory
		if err := db.Raw(`SELECT * FROM directories WHERE id IN ?`, dirIDs).Scan(&ds).Error; err != nil {
			return nil, err
		}
		converted, err := directoriesToDTO(db, ds)
		if err != nil {
			return nil, err
		}
		for _, d := range converted {
			dirs[d.ID] = d
		}
	}
	files := map[uuid.UUID]dto.File{}
	if len(fileIDs) > 0 {
		var fs []models.File
		if err := db.Raw(`SELECT * FROM files WHERE id IN ?`, fileIDs).Scan(&fs).Error; err != nil {
			return nil, err
		}
		converted, err := filesToDTO(db, fs)
		if err != nil {
			return nil, err
		}
		for _, f := range converted {
			files[f.ID] = f
		}
	}

	var parents []uuid.UUID
	for _, d := range dirs {
		parents = append(parents, *d.ParentID)
	}
	for _, f := range files {
		parents = append(parents, f.ParentID)
	}
	ancestors, err := loadAncestors(db, parents)
	if err != nil {
		return nil, err
	}

	out := make([]dto.SearchResult, 0, len(rows))
	for _, r := range rows {
		if r.Kind == "directory" {
			d := dirs[r.ID]
			out = append(out, dto.SearchResult{LibraryID: d.LibraryID, Type: "directory", Directory: &d, Path: pathTo(ancestors, d.ParentID)})
		} else {
			f := files[r.ID]
			out = append(out, dto.SearchResult{LibraryID: f.LibraryID, Type: "file", File: &f, Path: pathTo(ancestors, &f.ParentID)})
		}
	}
	return out, nil
}
