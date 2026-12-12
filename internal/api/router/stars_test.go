package router_test

import (
	"testing"

	"github.com/google/uuid"

	"gosync/internal/api/dto"
	"gosync/internal/testutil"
)

// stars lists the user's stars, following every page.
func stars(t *testing.T, srv *testutil.Server, token, query string) []dto.Star {
	t.Helper()
	var out []dto.Star
	cursor := ""
	for {
		path := "/stars?limit=2" + query
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		var page dto.StarPage
		srv.API.Do(testutil.Request{Method: "GET", Path: path, Token: token}).Want(t, 200).JSON(t, &page)
		out = append(out, page.Stars...)
		if page.NextCursor == nil {
			return out
		}
		cursor = *page.NextCursor
	}
}

// starNames describes each star as its path names and item name.
func starNames(ss []dto.Star) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		name := ""
		if s.Directory != nil {
			name = s.Directory.Name + "/"
		} else {
			name = s.File.Name
		}
		for j := len(s.Path) - 1; j >= 0; j-- {
			name = s.Path[j].Name + "/" + name
		}
		out[i] = name
	}
	return out
}

func wantStars(t *testing.T, got []dto.Star, want ...string) {
	t.Helper()
	names := starNames(got)
	if len(names) != len(want) {
		t.Fatalf("stars %q, want %q", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("stars %q, want %q", names, want)
		}
	}
}

func TestStars(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "stars@example.com")
	list := func(query string) []dto.Star { return stars(t, srv, l.u.Access, query) }

	projects := l.mkdir(l.u.RootID, "Projects")
	acme := l.mkdir(projects.Directory.ID.String(), "Acme")
	plan := l.createFile(acme.Directory.ID.String(), "plan.txt", "the plan")
	readme := l.createFile(l.u.RootID, "README", "hi")
	headSeq := func() int64 {
		var info struct {
			HeadSeq int64 `json:"head_seq"`
		}
		l.do("GET", "", nil).Want(t, 200).JSON(t, &info)
		return info.HeadSeq
	}
	hashBefore, seqBefore := l.rootHash(), headSeq()

	wantStars(t, list(""))

	// Starring is idempotent, needs no device, and lists newest first,
	// each with the folders on the way to it.
	l.do("PUT", "/directories/"+acme.Directory.ID.String()+"/star", nil, noDevice).Want(t, 204)
	l.do("PUT", "/files/"+plan.File.ID.String()+"/star", nil, noDevice).Want(t, 204)
	l.do("PUT", "/files/"+readme.File.ID.String()+"/star", nil, noDevice).Want(t, 204)
	l.do("PUT", "/directories/"+acme.Directory.ID.String()+"/star", nil, noDevice).Want(t, 204)
	got := list("")
	wantStars(t, got, "/README", "/Projects/Acme/plan.txt", "/Projects/Acme/")
	if got[0].Type != "file" || got[0].File.ID != readme.File.ID || len(got[0].File.Heads) != 1 {
		t.Fatalf("README star: %+v", got[0])
	}
	if got[2].Type != "directory" || got[2].Path[0].ID.String() != l.u.RootID || got[2].LibraryID.String() != l.u.LibraryID {
		t.Fatalf("Acme star: %+v", got[2])
	}

	// Stars are personal: they write no event and change no hash.
	if l.rootHash() != hashBefore || headSeq() != seqBefore {
		t.Fatal("starring changed the library")
	}

	// A star follows its item through renames and moves.
	l.do("PATCH", "/directories/"+acme.Directory.ID.String(), map[string]string{"name": "Acme Corp", "parent_id": l.u.RootID}).Want(t, 200)
	wantStars(t, list(""), "/README", "/Acme Corp/plan.txt", "/Acme Corp/")

	// Deleted items drop out of the list, and come back when restored.
	l.do("DELETE", "/directories/"+acme.Directory.ID.String(), nil).Want(t, 200)
	wantStars(t, list(""), "/README")
	l.do("POST", "/directories/"+acme.Directory.ID.String()+"/restore", nil).Want(t, 200)
	wantStars(t, list(""), "/README", "/Acme Corp/plan.txt", "/Acme Corp/")

	// Unstarring is idempotent too, and writes no event either.
	seqBefore = headSeq()
	l.do("DELETE", "/files/"+plan.File.ID.String()+"/star", nil, noDevice).Want(t, 204)
	l.do("DELETE", "/files/"+plan.File.ID.String()+"/star", nil, noDevice).Want(t, 204)
	wantStars(t, list(""), "/README", "/Acme Corp/")
	wantStars(t, list("&library_id="+l.u.LibraryID), "/README", "/Acme Corp/")
	wantStars(t, list("&library_id="+uuid.NewString()))

	if headSeq() != seqBefore {
		t.Fatal("unstarring wrote an event")
	}

	// Unknown items, items of the wrong kind, and bad parameters.
	l.do("PUT", "/files/"+uuid.NewString()+"/star", nil).Expect(t, 404, "not_found")
	l.do("PUT", "/files/"+acme.Directory.ID.String()+"/star", nil).Expect(t, 404, "not_found")
	l.do("PUT", "/directories/"+readme.File.ID.String()+"/star", nil).Expect(t, 404, "not_found")
	l.do("PUT", "/directories/nope/star", nil, invalid).Expect(t, 400, "invalid_request")
	srv.API.Do(testutil.Request{Method: "GET", Path: "/stars?library_id=nope", Token: l.u.Access, Invalid: true}).
		Expect(t, 400, "invalid_request")
	srv.API.Do(testutil.Request{Method: "GET", Path: "/stars?cursor=%25", Token: l.u.Access, Invalid: true}).
		Expect(t, 400, "invalid_request")
	srv.API.Do(testutil.Request{Method: "GET", Path: "/stars"}).Expect(t, 401, "unauthorized")
}

func TestStarsArePerUser(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	alice := newLib(t, srv, "alice-stars@example.com")
	bob := newLib(t, srv, "bob-stars@example.com")
	shared := alice.mkdir(alice.u.RootID, "Shared")
	sharedPath := "/directories/" + shared.Directory.ID.String() + "/star"

	bobInAlice := &lib{t: t, srv: srv, u: alice.u, device: bob.device}
	bobInAlice.u.Access = bob.u.Access

	// Bob can't star in a library he isn't in, or learn what's in it.
	bobInAlice.do("PUT", sharedPath, nil).Expect(t, 404, "not_found")

	// As a reader he can star, and his stars are his own.
	if err := srv.DB.Exec(`INSERT INTO library_members (library_id, user_id, role) VALUES (?, ?, 'reader')`,
		alice.u.LibraryID, bob.u.ID).Error; err != nil {
		t.Fatal(err)
	}
	bobInAlice.do("PUT", sharedPath, nil, noDevice).Want(t, 204)
	wantStars(t, stars(t, srv, bob.u.Access, ""), "/Shared/")
	wantStars(t, stars(t, srv, alice.u.Access, ""))

	alice.do("PUT", sharedPath, nil).Want(t, 204)
	bobInAlice.do("DELETE", sharedPath, nil, noDevice).Want(t, 204)
	wantStars(t, stars(t, srv, alice.u.Access, ""), "/Shared/")
	wantStars(t, stars(t, srv, bob.u.Access, ""))

	// Stars in a library he has left aren't listed.
	bobInAlice.do("PUT", sharedPath, nil, noDevice).Want(t, 204)
	if err := srv.DB.Exec(`DELETE FROM library_members WHERE library_id = ? AND user_id = ?`, alice.u.LibraryID, bob.u.ID).Error; err != nil {
		t.Fatal(err)
	}
	wantStars(t, stars(t, srv, bob.u.Access, ""))
}

func noDevice(r *testutil.Request) { delete(r.Headers, "X-Device-ID") }
