package router_test

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"gosync/internal/api/dto"
	"gosync/internal/testutil"
)

// search runs a search as the user and describes each result as its
// path and name, folders ending in "/".
func search(t *testing.T, srv *testutil.Server, token string, query url.Values, want int, mods ...func(*testutil.Request)) []string {
	t.Helper()
	r := testutil.Request{Method: "GET", Path: "/search?" + query.Encode(), Token: token}
	for _, m := range mods {
		m(&r)
	}
	resp := srv.API.Do(r).Want(t, want)
	if want != 200 {
		return nil
	}
	var page dto.SearchPage
	resp.JSON(t, &page)
	return searchNames(page.Results)
}

func searchNames(rs []dto.SearchResult) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		var parts []string
		for _, p := range r.Path {
			parts = append(parts, p.Name)
		}
		if r.Directory != nil {
			parts = append(parts, r.Directory.Name+"/")
		} else {
			parts = append(parts, r.File.Name)
		}
		out[i] = strings.Join(parts, "/")
	}
	return out
}

func wantResults(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: got %q, want %q", what, got, want)
	}
}

func TestSearch(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "search@example.com")
	find := func(query url.Values, mods ...func(*testutil.Request)) []string {
		t.Helper()
		return search(t, srv, l.u.Access, query, 200, mods...)
	}
	q := func(kv ...string) url.Values {
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Add(kv[i], kv[i+1])
		}
		return v
	}

	acme := l.mkdir(l.u.RootID, "Acme").Directory.ID.String()
	projects := l.mkdir(acme, "Acme Projects").Directory.ID.String()
	plan := l.createFile(projects, "Plan for ACME.TXT", "plan").File.ID.String()
	l.createFile(projects, "budget 2026.xlsx", "budget")
	photo := l.createFile(l.u.RootID, "beach photo.JPG", "jpg").File.ID.String()
	l.createFile(l.u.RootID, ".bashrc", "rc")
	l.createFile(l.u.RootID, "100%_done.md", "done")
	l.createFile(l.u.RootID, "1000 done.md", "done")
	old := l.createFile(l.u.RootID, "acme old.txt", "old").File.ID.String()
	l.do("DELETE", "/files/"+old, nil).Want(t, 200)
	l.do("PATCH", "/files/"+plan+"/tags", tagBody([]string{"Work", "Q3"})).Want(t, 200)
	l.do("PATCH", "/files/"+photo+"/tags", tagBody([]string{"Holiday"})).Want(t, 200)
	l.do("PATCH", "/directories/"+projects+"/tags", tagBody([]string{"work"})).Want(t, 200)

	// Names: each word anywhere, case ignored; an exact name first, then
	// names starting with the query. Deleted items and the root aren't
	// found.
	wantResults(t, "acme", find(q("q", "acme")), "/Acme/", "/Acme/Acme Projects/", "/Acme/Acme Projects/Plan for ACME.TXT")
	wantResults(t, "plan acme", find(q("q", "  PLAN   acme ")), "/Acme/Acme Projects/Plan for ACME.TXT")
	wantResults(t, "acme photo", find(q("q", "acme photo")))
	// % and _ match themselves; one long word lets short ones through.
	wantResults(t, "100%", find(q("q", "100%")), "/100%_done.md")
	wantResults(t, "0_d", find(q("q", "0_d")))
	wantResults(t, "do 1000", find(q("q", "do 1000")), "/1000 done.md")

	// Tags: all of them, case ignored; with words, both.
	wantResults(t, "tag WORK", find(q("tag", "WORK")), "/Acme/Acme Projects/", "/Acme/Acme Projects/Plan for ACME.TXT")
	wantResults(t, "tags work q3", find(q("tag", "work", "tag", "q3")), "/Acme/Acme Projects/Plan for ACME.TXT")
	wantResults(t, "plan tagged holiday", find(q("q", "plan", "tag", "Holiday")))

	// Types and extensions.
	wantResults(t, "images", find(q("type", "image")), "/beach photo.JPG")
	wantResults(t, "spreadsheets", find(q("type", "spreadsheet")), "/Acme/Acme Projects/budget 2026.xlsx")
	wantResults(t, "folders", find(q("type", "folder")), "/Acme/", "/Acme/Acme Projects/")
	wantResults(t, "folders named acme", find(q("type", "folder", "q", "projects")), "/Acme/Acme Projects/")
	// Without a name to rank by, by name without regard to case.
	wantResults(t, "text", find(q("type", "text")), "/100%_done.md", "/1000 done.md", "/Acme/Acme Projects/Plan for ACME.TXT")
	wantResults(t, ".txt", find(q("ext", ".TXT")), "/Acme/Acme Projects/Plan for ACME.TXT")
	wantResults(t, "md text", find(q("ext", "md", "type", "text", "q", "100%")), "/100%_done.md")
	wantResults(t, "md images", find(q("ext", "md", "type", "image")))
	wantResults(t, "folders with an extension", find(q("ext", "md", "type", "folder")))
	wantResults(t, "a dotfile has no extension", find(q("ext", "bashrc")))
	l.createFile(l.u.RootID, "B.dat", "b")
	l.createFile(l.u.RootID, "a.dat", "a")
	wantResults(t, "by name, case ignored", find(q("ext", "dat")), "/a.dat", "/B.dat")

	// Paging: the cursor carries on where the page ended.
	var page dto.SearchPage
	srv.API.Do(testutil.Request{Method: "GET", Path: "/search?q=acme&limit=2", Token: l.u.Access}).Want(t, 200).JSON(t, &page)
	wantResults(t, "page 1", searchNames(page.Results), "/Acme/", "/Acme/Acme Projects/")
	if page.NextCursor == nil {
		t.Fatal("no next cursor")
	}
	wantResults(t, "page 2", find(q("q", "acme", "limit", "2", "cursor", *page.NextCursor)), "/Acme/Acme Projects/Plan for ACME.TXT")

	// Results carry the item, its tags and its path.
	srv.API.Do(testutil.Request{Method: "GET", Path: "/search?tag=holiday", Token: l.u.Access}).Want(t, 200).JSON(t, &page)
	r := page.Results[0]
	if r.Type != "file" || r.File.ID.String() != photo || len(r.File.Heads) != 1 || r.LibraryID.String() != l.u.LibraryID ||
		len(r.Path) != 1 || r.Path[0].ID.String() != l.u.RootID || r.Path[0].Name != "" {
		t.Fatalf("result %+v", r)
	}
	wantTags(t, "result", r.File.Tags, "Holiday")

	// Refusals.
	for _, bad := range []struct {
		query url.Values
		mods  []func(*testutil.Request)
	}{
		{q(), nil},
		{q("q", "  "), nil},
		{q("q", "ab cd"), nil},
		{q("type", "movies"), []func(*testutil.Request){invalid}},
		{q("ext", "tar.gz"), nil},
		{q("q", strings.Repeat("x", 201)), []func(*testutil.Request){invalid}},
		{q("q", "acme", "cursor", "%%%"), nil},
		{q("q", "acme", "library_id", "nope"), []func(*testutil.Request){invalid}},
	} {
		search(t, srv, l.u.Access, bad.query, 400, bad.mods...)
	}
	search(t, srv, l.u.Access, q("tag", "a,b"), 400)
	srv.API.Do(testutil.Request{Method: "GET", Path: "/search?q=acme"}).Expect(t, 401, "unauthorized")
}

func TestSearchCoversOnlyTheCallersLibraries(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	alice := newLib(t, srv, "alice-search@example.com")
	bob := newLib(t, srv, "bob-search@example.com")
	alice.createFile(alice.u.RootID, "report alice.txt", "a")
	bob.createFile(bob.u.RootID, "report bob.txt", "b")
	reports := url.Values{"q": {"report"}}

	wantResults(t, "alice", search(t, srv, alice.u.Access, reports, 200), "/report alice.txt")
	wantResults(t, "bob", search(t, srv, bob.u.Access, reports, 200), "/report bob.txt")

	// Shared with Bob as a reader, Alice's library is searched too, and
	// can be searched alone.
	addMember(alice, alice.u.LibraryID, "bob-search@example.com", "reader").Want(t, 201)
	wantResults(t, "bob, shared", search(t, srv, bob.u.Access, reports, 200), "/report alice.txt", "/report bob.txt")
	only := url.Values{"q": {"report"}, "library_id": {alice.u.LibraryID}}
	wantResults(t, "bob, in alice's", search(t, srv, bob.u.Access, only, 200), "/report alice.txt")

	// Once he's removed, it isn't.
	for _, m := range members(alice, alice.u.LibraryID) {
		if m.Role == "reader" {
			alice.do("DELETE", "/members/"+m.User.ID, nil).Want(t, 204)
		}
	}
	wantResults(t, "bob, removed", search(t, srv, bob.u.Access, reports, 200), "/report bob.txt")
	wantResults(t, "bob, in alice's, removed", search(t, srv, bob.u.Access, only, 200))
}
