package router_test

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"gosync/internal/api/dto"
	"gosync/internal/api/payload"
	"gosync/internal/api/router"
	"gosync/internal/config"
	"gosync/internal/testutil"
)

// in is the same user and device working in another library.
func (l *lib) in(library payload.LibraryInfo) *lib {
	u := l.u
	u.LibraryID, u.RootID = library.ID, library.RootDirectoryID
	return &lib{t: l.t, srv: l.srv, u: u, device: l.device}
}

func (l *lib) library() payload.LibraryInfo {
	l.t.Helper()
	var out payload.LibraryInfo
	l.do("GET", "/", nil).Want(l.t, 200).JSON(l.t, &out)
	return out
}

func (l *lib) dir(id string) dto.Directory {
	l.t.Helper()
	var out dto.Directory
	l.do("GET", "/directories/"+id, nil).Want(l.t, 200).JSON(l.t, &out)
	return out
}

func (l *lib) invariants() {
	l.t.Helper()
	testutil.CheckInvariants(l.t, l.srv.DB, uuid.MustParse(l.u.LibraryID))
}

func wantSize(t *testing.T, what string, size, files, wantSize, wantFiles int64) {
	t.Helper()
	if size != wantSize || files != wantFiles {
		t.Errorf("%s: %d bytes in %d files, want %d in %d", what, size, files, wantSize, wantFiles)
	}
}

// Folder sizes follow every kind of write (PROTOCOL.md §17).
func TestFolderSizes(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "sizes@example.com")

	docs := l.mkdir(l.u.RootID, "Docs").Directory.ID.String()
	sub := l.mkdir(docs, "Sub").Directory.ID.String()
	if d := l.dir(sub); d.Size != 0 || d.FileCount != 0 {
		t.Errorf("a new folder is %d bytes in %d files", d.Size, d.FileCount)
	}
	a := l.createFile(docs, "a.txt", "hello")
	b := l.createFile(sub, "b.txt", "0123456789")
	l.invariants()

	d := l.dir(docs)
	wantSize(t, "Docs", d.Size, d.FileCount, 15, 2)
	d = l.dir(sub)
	wantSize(t, "Sub", d.Size, d.FileCount, 10, 1)
	lib := l.library()
	wantSize(t, "library", lib.Size, lib.FileCount, 15, 2)

	// Listings carry sizes too.
	var page dto.ChildPage
	l.do("GET", "/directories/"+l.u.RootID+"/children", nil).Want(t, 200).JSON(t, &page)
	if len(page.Entries) != 1 || page.Entries[0].Directory == nil || page.Entries[0].Directory.Size != 15 {
		t.Errorf("root listing = %+v, want Docs at 15 bytes", page.Entries)
	}

	// A new version replaces the file's size.
	l.newVersion(a.File.ID.String(), []uuid.UUID{a.File.Heads[0].ID}, "hi").Want(t, 201)
	d = l.dir(docs)
	wantSize(t, "Docs after an edit", d.Size, d.FileCount, 12, 2)

	// In a conflict, the newest head counts.
	b1 := b.File.Heads[0].ID
	l.newVersion(b.File.ID.String(), []uuid.UUID{b1}, "xx").Want(t, 201)
	l.newVersion(b.File.ID.String(), []uuid.UUID{b1}, "yyyyy").Want(t, 201)
	d = l.dir(sub)
	wantSize(t, "Sub in conflict", d.Size, d.FileCount, 5, 1)
	l.invariants()

	// Moving a folder moves its size.
	l.do("PATCH", "/directories/"+sub, map[string]string{"parent_id": l.u.RootID}).Want(t, 200)
	d = l.dir(docs)
	wantSize(t, "Docs without Sub", d.Size, d.FileCount, 2, 1)
	lib = l.library()
	wantSize(t, "library after the move", lib.Size, lib.FileCount, 7, 2)

	// A deleted folder keeps its total; the library loses it.
	l.do("DELETE", "/directories/"+docs, nil).Want(t, 200)
	d = l.dir(docs)
	wantSize(t, "deleted Docs", d.Size, d.FileCount, 2, 1)
	lib = l.library()
	wantSize(t, "library without Docs", lib.Size, lib.FileCount, 5, 1)

	l.do("POST", "/directories/"+docs+"/restore", nil).Want(t, 200)
	lib = l.library()
	wantSize(t, "library with Docs back", lib.Size, lib.FileCount, 7, 2)

	// A deleted file stops counting.
	l.do("DELETE", "/files/"+b.File.ID.String(), nil).Want(t, 200)
	d = l.dir(sub)
	wantSize(t, "Sub without b.txt", d.Size, d.FileCount, 0, 0)
	l.invariants()
}

func addMember(owner *lib, library, email, role string) *testutil.Response {
	owner.t.Helper()
	return owner.srv.API.Do(testutil.Request{Method: "POST", Path: "/libraries/" + library + "/members", Token: owner.u.Access,
		Body: map[string]string{"email": email, "role": role}})
}

func members(l *lib, library string) []payload.Member {
	l.t.Helper()
	var out payload.ListMembersResponse
	l.srv.API.Do(testutil.Request{Method: "GET", Path: "/libraries/" + library + "/members", Token: l.u.Access}).
		Want(l.t, 200).JSON(l.t, &out)
	return out.Members
}

func libraries(l *lib) []payload.LibraryInfo {
	l.t.Helper()
	var out payload.ListLibrariesResponse
	l.srv.API.Do(testutil.Request{Method: "GET", Path: "/libraries", Token: l.u.Access}).Want(l.t, 200).JSON(l.t, &out)
	return out.Libraries
}

// Libraries can be made, shared, renamed, left and deleted (PROTOCOL.md
// §16).
func TestLibrarySharing(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	alice := newLib(t, srv, "alice@example.com")
	bob := newLib(t, srv, "bob@example.com")

	// alice makes a library.
	var team payload.LibraryInfo
	srv.API.Do(testutil.Request{Method: "POST", Path: "/libraries", Token: alice.u.Access, Body: map[string]string{"name": "  Team / 2027 "}}).
		Want(t, 201).JSON(t, &team)
	if team.Name != "Team / 2027" || team.Role != "owner" || team.MemberCount != 1 || team.Owner.ID != alice.u.ID || team.Size != 0 {
		t.Fatalf("new library = %+v", team)
	}
	for _, bad := range []struct {
		name, code string
		invalid    bool // breaks the contract's own limits
	}{
		{"", "invalid_request", true},
		{"   ", "invalid_name", false},
		{"tab\there", "invalid_name", false},
		{strings.Repeat("x", 256), "invalid_request", true},
	} {
		srv.API.Do(testutil.Request{Method: "POST", Path: "/libraries", Token: alice.u.Access,
			Body: map[string]string{"name": bad.name}, Invalid: bad.invalid}).Expect(t, 400, bad.code)
	}
	if n := len(libraries(alice)); n != 2 {
		t.Fatalf("alice has %d libraries, want 2", n)
	}
	aliceTeam := alice.in(team)
	docs := aliceTeam.mkdir(team.RootDirectoryID, "Docs").Directory.ID.String()
	aliceTeam.createFile(docs, "plan.txt", "the plan")

	// Not shared yet: bob can't see it.
	bobTeam := bob.in(team)
	bobTeam.do("GET", "/", nil).Expect(t, 404, "not_found")

	// Sharing finds the account by email, in any case.
	var m payload.Member
	addMember(alice, team.ID, "BOB@example.com", "writer").Want(t, 201).JSON(t, &m)
	if m.User.ID != bob.u.ID || m.Role != "writer" {
		t.Fatalf("added %+v", m)
	}
	addMember(alice, team.ID, "bob@example.com", "reader").Expect(t, 409, "already_member")
	addMember(alice, team.ID, "nobody@example.com", "reader").Expect(t, 404, "not_found")
	srv.API.Do(testutil.Request{Method: "POST", Path: "/libraries/" + team.ID + "/members", Token: alice.u.Access,
		Body: map[string]string{"email": "bob@example.com", "role": "admin"}, Invalid: true}).Expect(t, 400, "invalid_request")

	// bob sees it, writes to it and lists its members, but can't manage it.
	var shared *payload.LibraryInfo
	for _, l := range libraries(bob) {
		if l.ID == team.ID {
			shared = &l
		}
	}
	if shared == nil || shared.Role != "writer" || shared.Owner.Email != "alice@example.com" || shared.MemberCount != 2 || shared.Size != 8 {
		t.Fatalf("bob's view of the library = %+v", shared)
	}
	bobTeam.mkdir(team.RootDirectoryID, "From Bob")
	ms := members(bob, team.ID)
	if len(ms) != 2 || ms[0].User.ID != alice.u.ID || ms[0].Role != "owner" || ms[1].User.ID != bob.u.ID {
		t.Fatalf("members = %+v", ms)
	}
	addMember(bob, team.ID, "alice@example.com", "reader").Expect(t, 403, "forbidden")
	bobTeam.do("PATCH", "/", map[string]string{"name": "Mine"}).Expect(t, 403, "forbidden")
	bobTeam.do("DELETE", "/", nil).Expect(t, 403, "forbidden")
	bobTeam.do("DELETE", "/members/"+alice.u.ID, nil).Expect(t, 403, "forbidden")

	// A reader reads but doesn't write.
	aliceTeam.do("PATCH", "/members/"+bob.u.ID, map[string]string{"role": "reader"}).Want(t, 200)
	bobTeam.do("POST", "/directories", map[string]string{"id": uuid.NewString(), "parent_id": team.RootDirectoryID, "name": "nope"}).
		Expect(t, 403, "forbidden")
	bobTeam.dir(docs)

	// The last owner can't step down or leave.
	aliceTeam.do("PATCH", "/members/"+alice.u.ID, map[string]string{"role": "writer"}).Expect(t, 409, "last_owner")
	aliceTeam.do("DELETE", "/members/"+alice.u.ID, nil).Expect(t, 409, "last_owner")
	aliceTeam.do("PATCH", "/members/"+uuid.NewString(), map[string]string{"role": "writer"}).Expect(t, 404, "not_found")

	// With a second owner, alice can leave.
	aliceTeam.do("PATCH", "/members/"+bob.u.ID, map[string]string{"role": "owner"}).Want(t, 200)
	aliceTeam.do("DELETE", "/members/"+alice.u.ID, nil).Want(t, 204)
	aliceTeam.do("GET", "/", nil).Expect(t, 404, "not_found")
	if n := len(libraries(alice)); n != 1 {
		t.Fatalf("alice has %d libraries after leaving, want 1", n)
	}

	// bob renames and deletes it, but not his last library.
	var renamed payload.LibraryInfo
	bobTeam.do("PATCH", "/", map[string]string{"name": "Bob's now"}).Want(t, 200).JSON(t, &renamed)
	if renamed.Name != "Bob's now" || renamed.Owner.ID != bob.u.ID {
		t.Errorf("renamed = %+v", renamed)
	}
	bobTeam.invariants()
	bobTeam.do("DELETE", "/", nil).Want(t, 204)
	bobTeam.do("GET", "/", nil).Expect(t, 404, "not_found")
	bob.do("DELETE", "/", nil).Expect(t, 409, "last_library")
}

// Removing a member takes their stars and pending sync state with it.
func TestRemovedMemberLeavesNothing(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	alice := newLib(t, srv, "alice@example.com")
	carol := newLib(t, srv, "carol@example.com")
	addMember(alice, alice.u.LibraryID, "carol@example.com", "reader").Want(t, 201)
	shared := carol.in(alice.library())
	docs := alice.mkdir(alice.u.RootID, "Docs").Directory.ID.String()
	shared.do("PUT", "/directories/"+docs+"/star", nil).Want(t, 204)
	srv.API.Do(testutil.Request{Method: "PUT", Path: "/devices/" + carol.device + "/sync-state", Token: carol.u.Access,
		Body: map[string]any{"library_id": alice.u.LibraryID, "acked_seq": 1, "root_hash": alice.library().RootHash}}).Want(t, 204)

	alice.do("DELETE", "/members/"+carol.u.ID, nil).Want(t, 204)
	var left struct{ Stars, States int64 }
	srv.DB.Raw(`SELECT (SELECT count(*) FROM stars WHERE user_id = ?) AS stars,
		(SELECT count(*) FROM device_sync_states WHERE device_id = ?) AS states`, carol.u.ID, carol.device).Scan(&left)
	if left.Stars != 0 || left.States != 0 {
		t.Errorf("after removal carol keeps %d stars and %d sync states", left.Stars, left.States)
	}
	shared.do("GET", "/directories/"+docs, nil).Expect(t, 404, "not_found")
}

// A watch stream ends soon after its user loses access, at the next ping.
func TestWatchEndsWhenAccessIsRemoved(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t, func(d *router.Deps) { d.WatchPing = 50 * time.Millisecond })
	alice := newLib(t, srv, "alice@example.com")
	bob := newLib(t, srv, "bob@example.com")
	addMember(alice, alice.u.LibraryID, "bob@example.com", "reader").Want(t, 201)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/v1/libraries/"+alice.u.LibraryID+"/sync/watch", nil)
	req.Header.Set("Authorization", "Bearer "+bob.u.Access)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := bufio.NewReader(resp.Body)
	if line, err := lines.ReadString('\n'); err != nil || line != "event: head\n" {
		t.Fatalf("first line %q, %v", line, err)
	}

	alice.do("DELETE", "/members/"+bob.u.ID, nil).Want(t, 204)
	// The stream ends by itself; reading to the end must not hit the
	// context's timeout.
	if _, err := io.Copy(io.Discard, lines); err != nil {
		t.Fatalf("stream didn't end: %v", err)
	}
}

// Adding members is limited per user: each try tells whether an account
// has the email.
func TestAddMemberRateLimit(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	alice := newLib(t, srv, "alice@example.com")
	for i := 0; i < config.AddMemberBurst; i++ {
		addMember(alice, alice.u.LibraryID, "nobody"+strconv.Itoa(i)+"@example.com", "reader").Expect(t, 404, "not_found")
	}
	addMember(alice, alice.u.LibraryID, "one-more@example.com", "reader").Expect(t, 429, "rate_limited")
	// Another user has their own allowance.
	bob := newLib(t, srv, "bob@example.com")
	addMember(bob, bob.u.LibraryID, "nobody@example.com", "reader").Expect(t, 404, "not_found")
}
