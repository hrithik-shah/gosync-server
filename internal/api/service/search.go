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
// and file type, and files by their text, across the libraries they're a
// member of (PROTOCOL.md §20). It reads only: no events, no locks.
// cmd/indexer reads files' text into content_text.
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
	content   bool     // search files' text too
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
	q := searchQuery{query: strings.TrimSpace(in.Query), libraryID: in.LibraryID, limit: in.Limit, dirs: true, files: true,
		content: !in.NamesOnly}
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
	fmt.Fprintf(&b, `SELECT '%s' AS kind, %s.id, %s.name, %s AS rank, 'name' AS match FROM %s %s
		WHERE %s.deleted_at IS NULL
		  AND %s.library_id IN (SELECT library_id FROM library_members WHERE user_id = @user)`,
		kind, alias, alias, rank, table, alias, alias, alias)
	if q.libraryID != nil {
		fmt.Fprintf(&b, ` AND %s.library_id = @library`, alias)
	}
	if kind == "directory" {
		b.WriteString(` AND d.parent_id IS NOT NULL`) // the root is the library
	}
	if len(q.words) > 0 {
		fmt.Fprintf(&b, ` AND %s`, q.nameMatches(alias))
	}
	q.filters(&b, alias, tagColumn)
	return b.String()
}

// nameMatches is SQL for: every word is in the name.
func (q searchQuery) nameMatches(alias string) string {
	conds := make([]string, len(q.words))
	for i := range q.words {
		conds[i] = fmt.Sprintf(`%s.name ILIKE @w%d`, alias, i)
	}
	return strings.Join(conds, " AND ")
}

// filters writes the tags and type a search is limited to.
func (q searchQuery) filters(b *strings.Builder, alias, tagColumn string) {
	for i := range q.tags {
		fmt.Fprintf(b, ` AND EXISTS (SELECT 1 FROM tags t WHERE t.%s = %s.id AND lower(t.name) = lower(@t%d))`, tagColumn, alias, i)
	}
	if tagColumn == "file_id" && q.exts != nil {
		fmt.Fprintf(b, ` AND %s IN @exts`, extensionOf(alias+".name"))
	}
}

// contentBranch finds files whose text has every word, where their name
// doesn't: the text of any of a file's heads (a file with a conflict has
// more than one). Its ranks are below 1, so they come after the names:
// the most relevant first, unless more than MaxRankedContent match.
// Ranking reads each one's index, so then they come by name instead.
func (q searchQuery) contentBranch() string {
	var b strings.Builder
	fmt.Fprintf(&b, `SELECT 'file' AS kind, m.id, m.name,
		max(CASE WHEN m.total <= %d
			THEN (SELECT ts_rank_cd(c.tsv, CAST(@tsq AS tsquery), 32) FROM content_text c WHERE c.content_hash = m.content_hash)
			ELSE 0 END) AS rank, 'content' AS match
		FROM (
			SELECT f.id, f.name, c.content_hash, count(*) OVER () AS total
			FROM content_text c
			JOIN file_versions v ON v.content_hash = c.content_hash
			JOIN file_heads h ON h.version_id = v.id
			JOIN files f ON f.id = h.file_id
			WHERE c.tsv @@ CAST(@tsq AS tsquery)
			  AND f.deleted_at IS NULL
			  AND f.library_id IN (SELECT library_id FROM library_members WHERE user_id = @user)`, config.MaxRankedContent)
	if q.libraryID != nil {
		b.WriteString(` AND f.library_id = @library`)
	}
	fmt.Fprintf(&b, ` AND NOT (%s)`, q.nameMatches("f"))
	q.filters(&b, "f", "file_id")
	b.WriteString(`) m GROUP BY m.id, m.name`)
	return b.String()
}

// textQuery is the search as a full-text query: the words as the
// indexer's text configuration splits them ('simple': no stemming, no
// stop words, any language), all of them, each the start of a word if
// it's 3 characters or more. Also the words themselves, for snippets.
func textQuery(db *gorm.DB, query string) (tsq string, lexemes []string, err error) {
	err = db.Raw(`SELECT lexeme FROM unnest(tsvector_to_array(to_tsvector('simple', ?))) AS lexeme`, query).Scan(&lexemes).Error
	if err != nil || len(lexemes) == 0 {
		return "", nil, err
	}
	terms := make([]string, len(lexemes))
	for i, l := range lexemes {
		terms[i] = "'" + tsEscaper.Replace(l) + "'"
		if utf8.RuneCountInString(l) >= 3 {
			terms[i] += ":*"
		}
	}
	return strings.Join(terms, " & "), lexemes, nil
}

var tsEscaper = strings.NewReplacer(`\`, `\\`, `'`, `''`)

type searchRow struct {
	Kind  string
	ID    uuid.UUID
	Match string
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
		var lexemes []string
		if q.files && q.content && len(q.words) > 0 {
			tsq, ls, err := textQuery(tx, q.query)
			if err != nil {
				return err
			}
			if tsq != "" {
				args["tsq"], lexemes = tsq, ls
				branches = append(branches, q.contentBranch())
				// The planner may scan every file's index for a common word,
				// which reads them all; the full-text index reads none.
				if err := tx.Exec(`SET LOCAL enable_seqscan = off`).Error; err != nil {
					return err
				}
			}
		}
		var rows []searchRow
		err := tx.Raw(`SELECT kind, id, match FROM (`+strings.Join(branches, " UNION ALL ")+`) r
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
		if err != nil {
			return err
		}
		return addSnippets(tx, page.Results, args["tsq"], lexemes)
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
			out = append(out, dto.SearchResult{LibraryID: d.LibraryID, Type: "directory", Directory: &d,
				Path: pathTo(ancestors, d.ParentID), Match: r.Match})
		} else {
			f := files[r.ID]
			out = append(out, dto.SearchResult{LibraryID: f.LibraryID, Type: "file", File: &f,
				Path: pathTo(ancestors, &f.ParentID), Match: r.Match})
		}
	}
	return out, nil
}

// Snippets are this many characters of a file's text, starting a little
// before the first word searched for.
const (
	snippetLength = 240
	snippetBefore = 60
)

type snippetRow struct {
	FileID   uuid.UUID
	Text     string
	CutStart bool
	CutEnd   bool
}

// addSnippets adds, to the results that matched by content, the text
// around the first of the words in the best matching head. Only the
// snippet leaves the database, not the text.
func addSnippets(db *gorm.DB, results []dto.SearchResult, tsq any, lexemes []string) error {
	var ids []uuid.UUID
	for _, r := range results {
		if r.Match == "content" {
			ids = append(ids, r.File.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var rows []snippetRow
	err := db.Raw(`
		SELECT DISTINCT ON (s.file_id) s.file_id, substring(s.body FROM s.start FOR @len) AS text,
			s.start > 1 AS cut_start, s.start + @len <= char_length(s.body) AS cut_end
		FROM (
			SELECT h.file_id, c.body, ts_rank_cd(c.tsv, CAST(@tsq AS tsquery), 32) AS rank,
				greatest(coalesce((
					SELECT min(p) FROM (SELECT strpos(lc.lower_body, l) AS p FROM unnest(string_to_array(@lexemes, ' ')) AS l) x
					WHERE p > 0), 1) - @before, 1) AS start
			FROM file_heads h
			JOIN file_versions v ON v.id = h.version_id
			JOIN content_text c ON c.content_hash = v.content_hash
			CROSS JOIN LATERAL (SELECT lower(c.body) AS lower_body OFFSET 0) lc
			WHERE h.file_id IN @ids AND c.tsv @@ CAST(@tsq AS tsquery)
		) s
		ORDER BY s.file_id, s.rank DESC`,
		map[string]any{"ids": ids, "tsq": tsq, "lexemes": strings.Join(lexemes, " "), "len": snippetLength, "before": snippetBefore},
	).Scan(&rows).Error
	if err != nil {
		return err
	}
	snippets := make(map[uuid.UUID]string, len(rows))
	for _, r := range rows {
		snippets[r.FileID] = snippet(r)
	}
	for i := range results {
		if s, ok := snippets[results[i].File.ID]; ok && results[i].Match == "content" {
			results[i].Snippet = &s
		}
	}
	return nil
}

// snippet tidies a window of text: on one line, without the parts of
// words cut off at either end, which are marked with an ellipsis.
func snippet(r snippetRow) string {
	text := strings.Join(strings.Fields(r.Text), " ")
	if r.CutStart {
		if i := strings.IndexByte(text, ' '); i >= 0 && i < len(text)/3 {
			text = text[i+1:]
		}
		text = "…" + text
	}
	if r.CutEnd {
		if i := strings.LastIndexByte(text, ' '); i > len(text)*2/3 {
			text = text[:i]
		}
		text += "…"
	}
	return text
}
