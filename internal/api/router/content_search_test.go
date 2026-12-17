package router_test

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"gosync/internal/api/dto"
	"gosync/internal/indexer"
	"gosync/internal/testutil"
)

func newIndexer(srv *testutil.Server, maxText int) *indexer.Indexer {
	x := &indexer.Extractor{MaxFileSize: 10 << 20, MaxText: maxText, TempDir: ""}
	return indexer.New(srv.DB, srv.Blobs, x, time.Minute)
}

func drain(t *testing.T, ix *indexer.Indexer) int {
	t.Helper()
	n, err := ix.Drain(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func searchPage(t *testing.T, srv *testutil.Server, token string, query url.Values) dto.SearchPage {
	t.Helper()
	var page dto.SearchPage
	srv.API.Do(testutil.Request{Method: "GET", Path: "/search?" + query.Encode(), Token: token}).Want(t, 200).JSON(t, &page)
	return page
}

// described is each result as its path, how it matched and its snippet.
func described(page dto.SearchPage) []string {
	out := make([]string, len(page.Results))
	for i, name := range searchNames(page.Results) {
		r := page.Results[i]
		out[i] = name + " [" + r.Match + "]"
		if r.Snippet != nil {
			out[i] += " " + *r.Snippet
		}
	}
	return out
}

type contentRow struct {
	State     string
	Format    *string
	Note      *string
	Attempts  int
	Extractor int
	Body      *string
}

func contentState(t *testing.T, srv *testutil.Server, content string) contentRow {
	t.Helper()
	var rows []contentRow
	if err := srv.DB.Raw(`SELECT state, format, note, attempts, extractor, body FROM content_text WHERE content_hash = ?`,
		contentHash(content)).Scan(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("content_text rows for %q: %d", content, len(rows))
	}
	return rows[0]
}

func TestContentSearch(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "content-search@example.com")
	ix := newIndexer(srv, 1<<20)
	find := func(kv ...string) []string {
		t.Helper()
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Add(kv[i], kv[i+1])
		}
		return described(searchPage(t, srv, l.u.Access, v))
	}

	docs := l.mkdir(l.u.RootID, "Docs").Directory.ID.String()
	meeting := l.createFile(docs, "meeting.txt", "Agenda: the quarterly\n\nbudget review, then lunch.").File.ID
	l.createFile(l.u.RootID, "Quarterly budget.md", "numbers only")
	l.createFile(l.u.RootID, "page.html", "<html><head><title>Overview</title><script>var quarterly = 'budget';</script></head>"+
		"<body><p>The <b>quarterly</b> budget, in brief.</p></body></html>")
	long := strings.Repeat("filler words go here. ", 30) + "Then the quarterly budget is due." + strings.Repeat(" More filler.", 40)
	l.createFile(l.u.RootID, "long.txt", long)
	gone := l.createFile(l.u.RootID, "gone.txt", "quarterly budget, deleted").File.ID.String()
	l.do("DELETE", "/files/"+gone, nil).Want(t, 200)
	l.createFile(l.u.RootID, "picture.png", "\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR quarterly budget")

	// Someone else, with the same text in a file of theirs: it's stored
	// once and read once, and each finds only their own.
	bob := newLib(t, srv, "content-search-bob@example.com")
	bob.createFile(bob.u.RootID, "bob.txt", "Agenda: the quarterly\n\nbudget review, then lunch.")

	// Until an indexer reads them, only names match.
	wantResults(t, "before indexing", find("q", "quarterly budget"), "/Quarterly budget.md [name]")
	if n := drain(t, ix); n != 6 {
		t.Fatalf("indexed %d contents, want 6", n)
	}
	if n := drain(t, ix); n != 0 {
		t.Fatalf("indexed %d more, want none", n)
	}

	got := find("q", "quarterly budget")
	wantResults(t, "names first", got[:1], "/Quarterly budget.md [name]")
	slices.Sort(got[1:])
	if len(got) != 4 {
		t.Fatalf("then contents: %q", got)
	}
	wantResults(t, "then contents", []string{got[1], got[3]},
		"/Docs/meeting.txt [content] Agenda: the quarterly budget review, then lunch.",
		"/page.html [content] Overview The quarterly budget, in brief.",
	)
	// A snippet of a long text: around the words, cut between words.
	snip, _ := strings.CutPrefix(got[2], "/long.txt [content] ")
	if !strings.HasPrefix(snip, "…filler words go here.") || !strings.Contains(snip, " Then the quarterly budget is due. More filler.") ||
		!strings.HasSuffix(snip, " More…") || utf8.RuneCountInString(snip) > 242 {
		t.Fatalf("long snippet: %q", snip)
	}
	wantResults(t, "names only", find("q", "quarterly budget", "content", "false"), "/Quarterly budget.md [name]")

	// Words match the start of words in the text, in any order.
	wantResults(t, "prefixes", find("q", "revi budg"), "/Docs/meeting.txt [content] Agenda: the quarterly budget review, then lunch.")
	wantResults(t, "a short word is a whole word", find("q", "lunch th"))
	wantResults(t, "not every word", find("q", "quarterly nonsense"))
	// Scripts aren't text.
	wantResults(t, "script", find("q", "var quarterly"))

	// Tags, types and libraries limit what's found in text, too.
	l.do("PATCH", "/files/"+meeting.String()+"/tags", tagBody([]string{"Work"})).Want(t, 200)
	wantResults(t, "tag", find("q", "budget", "tag", "work"), "/Docs/meeting.txt [content] Agenda: the quarterly budget review, then lunch.")
	got = find("q", "budget", "type", "text")
	wantResults(t, "type: the name first", got[:1], "/Quarterly budget.md [name]")
	if len(got) != 3 || !strings.HasPrefix(got[1], "/") || strings.Contains(strings.Join(got, ""), "page.html") {
		t.Fatalf("type: %q", got)
	}
	wantResults(t, "folder", find("q", "budget", "type", "folder"))
	wantResults(t, "bob's library", find("q", "lunch", "library_id", bob.u.LibraryID))
	wantResults(t, "bob", described(searchPage(t, srv, bob.u.Access, url.Values{"q": {"lunch"}})),
		"/bob.txt [content] Agenda: the quarterly budget review, then lunch.")

	// A new version is searched by its own text; the old one's isn't.
	l.edit(meeting.String(), []uuid.UUID{l.head(meeting.String()).ID}, "Minutes: nothing decided.", false)
	wantResults(t, "before the new version's read", find("q", "lunch"))
	drain(t, ix)
	wantResults(t, "new version", find("q", "decided"), "/Docs/meeting.txt [content] Minutes: nothing decided.")

	// What wasn't read, and why.
	png := contentState(t, srv, "\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR quarterly budget")
	if png.State != "skipped" || *png.Format != "image/png" || png.Body != nil {
		t.Fatalf("png: %+v", png)
	}
	html := contentState(t, srv, "<html><head><title>Overview</title><script>var quarterly = 'budget';</script></head>"+
		"<body><p>The <b>quarterly</b> budget, in brief.</p></body></html>")
	if html.State != "done" || *html.Format != "markup" || html.Extractor != indexer.ExtractorVersion || html.Attempts != 1 {
		t.Fatalf("html: %+v", html)
	}
}

func TestContentSearchPages(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "content-pages@example.com")
	for i := range 5 {
		l.createFile(l.u.RootID, fmt.Sprintf("note %d.txt", i), fmt.Sprintf("needle number %d", i))
	}
	l.createFile(l.u.RootID, "needle.txt", "no match inside")
	drain(t, newIndexer(srv, 1<<20))

	var all []string
	q := url.Values{"q": {"needle"}, "limit": {"2"}}
	for range 10 {
		page := searchPage(t, srv, l.u.Access, q)
		all = append(all, searchNames(page.Results)...)
		if page.NextCursor == nil {
			break
		}
		q.Set("cursor", *page.NextCursor)
	}
	wantResults(t, "pages", all, "/needle.txt", "/note 0.txt", "/note 1.txt", "/note 2.txt", "/note 3.txt", "/note 4.txt")
}

func TestIndexer(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "indexer@example.com")
	ix := newIndexer(srv, 1<<20)
	ctx := context.Background()
	exec := func(sql string, args ...any) int64 {
		t.Helper()
		res := srv.DB.Exec(sql, args...)
		if res.Error != nil {
			t.Fatal(res.Error)
		}
		return res.RowsAffected
	}
	found := func(q string) []string {
		t.Helper()
		return searchNames(searchPage(t, srv, l.u.Access, url.Values{"q": {q}}).Results)
	}

	keep := l.createFile(l.u.RootID, "keep.txt", "first draft").File.ID.String()
	l.createFile(l.u.RootID, "bad.docx", "PK\x03\x04 a damaged document")
	drain(t, ix)
	if bad := contentState(t, srv, "PK\x03\x04 a damaged document"); bad.State != "failed" || *bad.Format != "zip" || bad.Note == nil {
		t.Fatalf("damaged document: %+v", bad)
	}

	// A newer indexer reads content again; meanwhile search uses the text
	// it has.
	exec(`UPDATE content_text SET extractor = 0`)
	if n, err := ix.Prepare(ctx); err != nil || n != 2 {
		t.Fatalf("prepare: %d, %v", n, err)
	}
	wantResults(t, "while waiting", found("draft"), "/keep.txt")
	drain(t, ix)
	if c := contentState(t, srv, "first draft"); c.State != "done" || c.Extractor != indexer.ExtractorVersion || c.Attempts != 1 {
		t.Fatalf("read again: %+v", c)
	}

	// PDFs skipped for want of pdftotext are read once it's installed.
	exec(`UPDATE content_text SET state = 'skipped', format = 'pdf', note = ?, tsv = NULL, body = NULL
		WHERE content_hash = ?`, indexer.ReasonNoPDFReader, contentHash("first draft"))
	if n, _ := ix.Prepare(ctx); n != 0 {
		t.Fatalf("prepare without pdftotext: %d", n)
	}
	withPDF := indexer.New(srv.DB, srv.Blobs, &indexer.Extractor{MaxFileSize: 1 << 20, MaxText: 1 << 20, PDFToText: "pdftotext"}, time.Minute)
	if n, _ := withPDF.Prepare(ctx); n != 1 {
		t.Fatalf("prepare with pdftotext: %d", n)
	}
	drain(t, ix)

	// The sweep queues heads that have no row, and removes, after an
	// hour, the text of content no file has.
	l.edit(keep, []uuid.UUID{l.head(keep).ID}, "second draft", false)
	exec(`DELETE FROM content_text WHERE content_hash = ?`, contentHash("second draft"))
	exec(`UPDATE content_text SET created_at = now() - interval '2 hours'`)
	queued, removed, err := ix.Sweep(ctx)
	if err != nil || queued != 1 || removed != 1 {
		t.Fatalf("sweep: queued %d, removed %d, %v", queued, removed, err)
	}
	drain(t, ix)
	wantResults(t, "after the sweep", found("second"), "/keep.txt")
	// Deleted files keep their text, which comes back with them.
	l.do("DELETE", "/files/"+keep, nil).Want(t, 200)
	if _, removed, _ := ix.Sweep(ctx); removed != 0 {
		t.Fatalf("sweep removed a deleted file's text")
	}

	// Content squashed before it's read is forgotten, so a file that has
	// it later is read.
	take := l.createFile(l.u.RootID, "take.txt", "first take").File.ID.String()
	l.edit(take, []uuid.UUID{l.head(take).ID}, "second take", true)
	drain(t, ix)
	var rows int64
	srv.DB.Raw(`SELECT count(*) FROM content_text WHERE content_hash = ?`, contentHash("first take")).Scan(&rows)
	if rows != 0 {
		t.Fatalf("squashed content kept its row")
	}
	l.createFile(l.u.RootID, "again.txt", "first take")
	drain(t, ix)
	wantResults(t, "the same content, later", found("first"), "/again.txt")

	// Content that keeps stopping the indexer is given up on.
	l.createFile(l.u.RootID, "crash.txt", "crashes the indexer")
	exec(`UPDATE content_text SET attempts = 3 WHERE content_hash = ?`, contentHash("crashes the indexer"))
	drain(t, ix)
	if c := contentState(t, srv, "crashes the indexer"); c.State != "failed" || c.Attempts != 4 {
		t.Fatalf("crash: %+v", c)
	}
	// A claim another indexer holds is left alone until it lapses.
	l.createFile(l.u.RootID, "held.txt", "held by another")
	exec(`UPDATE content_text SET lease_until = now() + interval '1 hour' WHERE content_hash = ?`, contentHash("held by another"))
	if n := drain(t, ix); n != 0 {
		t.Fatalf("read held content")
	}
	exec(`UPDATE content_text SET lease_until = now() - interval '1 second' WHERE content_hash = ?`, contentHash("held by another"))
	if n := drain(t, ix); n != 1 {
		t.Fatalf("didn't read lapsed content")
	}
}

// Text whose full-text index would be too large is cut until it fits.
func TestIndexerLargeText(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "indexer-large@example.com")
	var b strings.Builder
	for i := 0; b.Len() < 3<<20; i++ {
		fmt.Fprintf(&b, "w%07x ", i)
	}
	data := []byte(b.String())
	l.do("POST", "/files", map[string]any{"id": uuid.NewString(), "parent_id": l.u.RootID, "name": "words.txt",
		"version": l.chunkedVersion(data)}).Want(t, 201)
	drain(t, newIndexer(srv, 4<<20))

	var row struct {
		State string
		Size  int
	}
	srv.DB.Raw(`SELECT state, length(body) AS size FROM content_text WHERE content_hash = ?`, sha(data)).Scan(&row)
	if row.State != "done" || row.Size == 0 || row.Size >= len(data) {
		t.Fatalf("large text: %+v", row)
	}
	wantResults(t, "start of the text", searchNames(searchPage(t, srv, l.u.Access, url.Values{"q": {"w0000001"}}).Results), "/words.txt")
}
