package router_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"gosync/internal/api/payload"
	"gosync/internal/testutil"
)

// promote makes the user an admin, as gosync-admin does.
func promote(t *testing.T, srv *testutil.Server, u testutil.User) {
	t.Helper()
	if err := srv.DB.Exec(`UPDATE users SET role = 'admin' WHERE id = ?`, u.ID).Error; err != nil {
		t.Fatal(err)
	}
}

// call sends a request with the user's token.
func call(srv *testutil.Server, u testutil.User, method, path string, body any, mods ...func(*testutil.Request)) *testutil.Response {
	r := testutil.Request{Method: method, Path: path, Token: u.Access, Body: body}
	for _, m := range mods {
		m(&r)
	}
	return srv.API.Do(r)
}

func account(t *testing.T, srv *testutil.Server, u testutil.User) payload.AccountResponse {
	t.Helper()
	var out payload.AccountResponse
	call(srv, u, "GET", "/account", nil).Want(t, 200).JSON(t, &out)
	return out
}

func adminUser(t *testing.T, srv *testutil.Server, admin testutil.User, id string) payload.AdminUser {
	t.Helper()
	var out payload.AdminUser
	call(srv, admin, "GET", "/admin/users/"+id, nil).Want(t, 200).JSON(t, &out)
	return out
}

func patchUser(srv *testutil.Server, admin testutil.User, id string, body map[string]any, mods ...func(*testutil.Request)) *testutil.Response {
	return call(srv, admin, "PATCH", "/admin/users/"+id, body, mods...)
}

func login(srv *testutil.Server, email, password string) *testutil.Response {
	return srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/login",
		Body: map[string]string{"email": email, "password": password}})
}

func TestAccount(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t, testutil.WithUserQuota(1000))
	l := newLib(t, srv, "Account@Example.com")

	a := account(t, srv, l.u)
	if a.ID != l.u.ID || a.Email != "account@example.com" || a.Role != "user" || a.QuotaBytes != 1000 || a.UsedBytes != 0 {
		t.Errorf("account = %+v", a)
	}
	l.upload("hello")
	if got := account(t, srv, l.u).UsedBytes; got != 5 {
		t.Errorf("used_bytes = %d, want 5", got)
	}
}

// Admins manage accounts, never what's in libraries (PROTOCOL.md §18.2).
func TestAdminAccess(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	admin := newLib(t, srv, "admin-access@example.com")
	alice := newLib(t, srv, "alice-access@example.com")
	alice.createFile(alice.u.RootID, "secret.txt", "private")

	for _, path := range []string{"/admin/users", "/admin/libraries", "/admin/users/" + alice.u.ID, "/admin/libraries/" + alice.u.LibraryID} {
		call(srv, admin.u, "GET", path, nil).Expect(t, 403, "forbidden")
	}
	call(srv, admin.u, "DELETE", "/admin/libraries/"+alice.u.LibraryID, nil).Expect(t, 403, "forbidden")

	promote(t, srv, admin.u)
	if got := account(t, srv, admin.u).Role; got != "admin" {
		t.Errorf("role = %q, want admin", got)
	}
	call(srv, admin.u, "GET", "/admin/users", nil).Want(t, 200)

	// Being an admin opens no library.
	call(srv, admin.u, "GET", "/libraries/"+alice.u.LibraryID, nil).Expect(t, 404, "not_found")
	call(srv, admin.u, "GET", "/libraries/"+alice.u.LibraryID+"/directories/"+alice.u.RootID+"/children", nil).
		Expect(t, 404, "not_found")
	if libs := libraries(admin); len(libs) != 1 || libs[0].ID != admin.u.LibraryID {
		t.Errorf("the admin's libraries = %+v", libs)
	}

	// A library's metadata, without its files.
	var detail payload.AdminLibraryDetail
	resp := call(srv, admin.u, "GET", "/admin/libraries/"+alice.u.LibraryID, nil).Want(t, 200)
	resp.JSON(t, &detail)
	if detail.FileCount != 1 || detail.Size != 7 || detail.Owner == nil || detail.Owner.ID != alice.u.ID ||
		len(detail.Members) != 1 || detail.Members[0].Role != "owner" {
		t.Errorf("library = %+v", detail)
	}
	if strings.Contains(string(resp.Body), "secret.txt") {
		t.Errorf("an admin saw a file name: %s", resp.Body)
	}
}

func TestAdminManagesUsers(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t, testutil.WithUserQuota(1000))
	admin := newLib(t, srv, "admin-users@example.com")
	promote(t, srv, admin.u)

	t.Run("create", func(t *testing.T) {
		var u payload.AdminUser
		call(srv, admin.u, "POST", "/admin/users", map[string]any{
			"email": "New@Example.com", "name": " New Person ", "password": "a new password", "quota_bytes": 10,
		}).Want(t, 201).JSON(t, &u)
		if u.Email != "new@example.com" || u.Name != "New Person" || u.Role != "user" || u.QuotaBytes == nil ||
			*u.QuotaBytes != 10 || u.EffectiveQuotaBytes != 10 || u.LibraryCount != 1 || u.Disabled {
			t.Errorf("created %+v", u)
		}
		login(srv, "new@example.com", "a new password").Want(t, 200)

		call(srv, admin.u, "POST", "/admin/users", map[string]any{
			"email": "new@example.com", "name": "Again", "password": "a new password",
		}).Expect(t, 409, "email_taken")
		call(srv, admin.u, "POST", "/admin/users", map[string]any{
			"email": "neg@example.com", "name": "Neg", "password": "a new password", "quota_bytes": -1,
		}, invalid).Expect(t, 400, "invalid_request")
		patchUser(srv, admin.u, u.ID, map[string]any{"quota_bytes": -1}, invalid).Expect(t, 400, "invalid_request")

		// null returns the account to the server's quota.
		patchUser(srv, admin.u, u.ID, map[string]any{"quota_bytes": nil}).Want(t, 200).JSON(t, &u)
		if u.QuotaBytes != nil || u.EffectiveQuotaBytes != 1000 {
			t.Errorf("after clearing the quota: %+v", u)
		}
		patchUser(srv, admin.u, u.ID, map[string]any{"quota_bytes": 0}).Want(t, 200).JSON(t, &u)
		if u.QuotaBytes == nil || *u.QuotaBytes != 0 || u.EffectiveQuotaBytes != 0 {
			t.Errorf("after an unlimited quota: %+v", u)
		}
		// Absent fields stay as they are.
		patchUser(srv, admin.u, u.ID, map[string]any{"name": "Renamed"}).Want(t, 200).JSON(t, &u)
		if u.Name != "Renamed" || u.QuotaBytes == nil || *u.QuotaBytes != 0 {
			t.Errorf("after renaming: %+v", u)
		}
	})

	t.Run("list", func(t *testing.T) {
		for _, e := range []string{"list-a@example.com", "list-b@example.com", "list-c@example.com"} {
			srv.SignUp(t, e)
		}
		var page payload.ListUsersResponse
		call(srv, admin.u, "GET", "/admin/users?q=LIST-&limit=2&offset=1", nil).Want(t, 200).JSON(t, &page)
		if page.Total != 3 || len(page.Users) != 2 || page.Users[0].Email != "list-b@example.com" ||
			page.Users[1].Email != "list-c@example.com" {
			t.Errorf("page = %+v", page)
		}
		// LIKE's wildcards in q are literal.
		call(srv, admin.u, "GET", "/admin/users?q=%25", nil).Want(t, 200).JSON(t, &page)
		if page.Total != 0 {
			t.Errorf("q=%% matched %d", page.Total)
		}
		call(srv, admin.u, "GET", "/admin/users?limit=0", nil, invalid).Expect(t, 400, "invalid_request")
	})

	t.Run("email and password", func(t *testing.T) {
		bob := newLib(t, srv, "bob-users@example.com")
		patchUser(srv, admin.u, bob.u.ID, map[string]any{"email": "admin-users@example.com"}).Expect(t, 409, "email_taken")
		patchUser(srv, admin.u, bob.u.ID, map[string]any{"email": "Bob2@Example.com", "password": "another password"}).Want(t, 200)
		login(srv, "bob-users@example.com", testutil.Password).Expect(t, 401, "unauthorized")
		var fresh payload.AuthResponse
		login(srv, "bob2@example.com", "another password").Want(t, 200).JSON(t, &fresh)
		// A new password ends the account's other sessions, without ending
		// the new one when they try to refresh.
		srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/refresh", Body: map[string]string{"refresh_token": bob.u.Refresh}}).
			Expect(t, 401, "unauthorized")
		srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/refresh", Body: map[string]string{"refresh_token": fresh.RefreshToken}}).
			Want(t, 200)
	})

	t.Run("disable", func(t *testing.T) {
		carol := newLib(t, srv, "carol-users@example.com")
		f := carol.createFile(carol.u.RootID, "a.txt", "aaa")
		link := carol.downloadLink(f.File.ID.String(), f.File.Heads[0].ID.String())

		var u payload.AdminUser
		patchUser(srv, admin.u, carol.u.ID, map[string]any{"disabled": true}).Want(t, 200).JSON(t, &u)
		if !u.Disabled || u.DisabledAt == nil {
			t.Errorf("disabled = %+v", u)
		}
		// At once, though the access token hasn't expired.
		call(srv, carol.u, "GET", "/account", nil).Expect(t, 403, "account_disabled")
		carol.do("PATCH", "", map[string]string{"name": "Mine"}).Expect(t, 403, "account_disabled")
		download(srv, link, nil).Expect(t, 404, "not_found")
		login(srv, "carol-users@example.com", testutil.Password).Expect(t, 403, "account_disabled")
		login(srv, "carol-users@example.com", "wrong password").Expect(t, 401, "unauthorized")
		srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/refresh", Body: map[string]string{"refresh_token": carol.u.Refresh}}).
			Expect(t, 401, "unauthorized")
		// Logout still works.
		srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/logout", Token: carol.u.Access,
			Body: map[string]string{"refresh_token": carol.u.Refresh}}).Want(t, 204)

		patchUser(srv, admin.u, carol.u.ID, map[string]any{"disabled": false}).Want(t, 200).JSON(t, &u)
		if u.Disabled || u.DisabledAt != nil {
			t.Errorf("enabled = %+v", u)
		}
		login(srv, "carol-users@example.com", testutil.Password).Want(t, 200)
	})

	t.Run("own account and last admin", func(t *testing.T) {
		patchUser(srv, admin.u, admin.u.ID, map[string]any{"disabled": true}).Expect(t, 409, "own_account")
		call(srv, admin.u, "DELETE", "/admin/users/"+admin.u.ID, nil).Expect(t, 409, "own_account")
		patchUser(srv, admin.u, admin.u.ID, map[string]any{"role": "user"}).Expect(t, 409, "last_admin")

		// A disabled admin doesn't count.
		dave := srv.SignUp(t, "dave-users@example.com")
		promote(t, srv, dave)
		patchUser(srv, admin.u, dave.ID, map[string]any{"disabled": true}).Want(t, 200)
		patchUser(srv, admin.u, admin.u.ID, map[string]any{"role": "user"}).Expect(t, 409, "last_admin")

		patchUser(srv, admin.u, dave.ID, map[string]any{"disabled": false}).Want(t, 200)
		patchUser(srv, admin.u, admin.u.ID, map[string]any{"role": "user"}).Want(t, 200)
		call(srv, admin.u, "GET", "/admin/users", nil).Expect(t, 403, "forbidden")
		call(srv, dave, "DELETE", "/admin/users/"+admin.u.ID, nil).Want(t, 200)
		call(srv, dave, "PATCH", "/admin/users/"+dave.ID, map[string]any{"role": "user"}).Expect(t, 409, "last_admin")
	})

	t.Run("unknown user", func(t *testing.T) {
		admin2 := srv.SignUp(t, "admin2-users@example.com")
		promote(t, srv, admin2)
		missing := "00000000-0000-4000-8000-000000000000"
		call(srv, admin2, "GET", "/admin/users/"+missing, nil).Expect(t, 404, "not_found")
		patchUser(srv, admin2, missing, map[string]any{"name": "x"}).Expect(t, 404, "not_found")
		call(srv, admin2, "DELETE", "/admin/users/"+missing, nil).Expect(t, 404, "not_found")
	})
}

func TestAdminDeletesUser(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	admin := newLib(t, srv, "admin-delete@example.com")
	promote(t, srv, admin.u)
	alice := newLib(t, srv, "alice-delete@example.com")
	bob := newLib(t, srv, "bob-delete@example.com")
	carol := newLib(t, srv, "carol-delete@example.com")
	dave := newLib(t, srv, "dave-delete@example.com")

	// Bob's own library, which only he uses; a team library of his,
	// shared with Dave (reader, earlier) and Carol (writer); and Alice's,
	// shared with him.
	var team payload.LibraryInfo
	call(srv, bob.u, "POST", "/libraries", map[string]string{"name": "Team"}).Want(t, 201).JSON(t, &team)
	addMember(bob, team.ID, "dave-delete@example.com", "reader").Want(t, 201)
	addMember(bob, team.ID, "carol-delete@example.com", "writer").Want(t, 201)
	addMember(alice, alice.u.LibraryID, "bob-delete@example.com", "owner").Want(t, 201)

	var d payload.DeleteUserResponse
	call(srv, admin.u, "DELETE", "/admin/users/"+bob.u.ID, nil).Want(t, 200).JSON(t, &d)
	if d.DeletedLibraries != 1 || d.TransferredLibraries != 1 {
		t.Errorf("deletion = %+v", d)
	}

	call(srv, bob.u, "GET", "/account", nil).Expect(t, 401, "unauthorized")
	login(srv, "bob-delete@example.com", testutil.Password).Expect(t, 401, "unauthorized")
	call(srv, admin.u, "GET", "/admin/libraries/"+bob.u.LibraryID, nil).Expect(t, 404, "not_found")

	// The writer outranks the reader who joined first.
	ms := members(carol, team.ID)
	if len(ms) != 2 || ms[0].User.ID != carol.u.ID || ms[0].Role != "owner" || ms[1].User.ID != dave.u.ID || ms[1].Role != "reader" {
		t.Errorf("team members = %+v", ms)
	}
	if ms := members(alice, alice.u.LibraryID); len(ms) != 1 || ms[0].User.ID != alice.u.ID {
		t.Errorf("Alice's library's members = %+v", ms)
	}
}

func TestAdminLibraries(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t, testutil.WithLimits(64<<20, 5000))
	admin := newLib(t, srv, "admin-libs@example.com")
	promote(t, srv, admin.u)
	erin := newLib(t, srv, "erin-libs@example.com")
	erin.createFile(erin.u.RootID, "a.txt", "12345")
	var shared payload.LibraryInfo
	call(srv, erin.u, "POST", "/libraries", map[string]string{"name": "Erin's Photos"}).Want(t, 201).JSON(t, &shared)
	addMember(erin, shared.ID, "admin-libs@example.com", "reader").Want(t, 201)

	var page payload.ListAdminLibrariesResponse
	call(srv, admin.u, "GET", "/admin/libraries?q=erin-libs", nil).Want(t, 200).JSON(t, &page)
	if page.Total != 2 || len(page.Libraries) != 2 || page.Libraries[0].Name != "Erin's Photos" {
		t.Fatalf("page = %+v", page)
	}
	home := page.Libraries[1]
	if home.ID != erin.u.LibraryID || home.Owner == nil || home.Owner.Email != "erin-libs@example.com" ||
		home.FileCount != 1 || home.Size != 5 || home.BytesUsed != 5 || home.QuotaBytes != 5000 || home.MemberCount != 1 {
		t.Errorf("Erin's library = %+v", home)
	}
	call(srv, admin.u, "GET", "/admin/libraries?q=photos", nil).Want(t, 200).JSON(t, &page)
	if page.Total != 1 || page.Libraries[0].MemberCount != 2 {
		t.Errorf("by name: %+v", page)
	}

	// Even an owner's only library.
	call(srv, admin.u, "DELETE", "/admin/libraries/"+erin.u.LibraryID, nil).Want(t, 204)
	call(srv, admin.u, "DELETE", "/admin/libraries/"+erin.u.LibraryID, nil).Expect(t, 404, "not_found")
	erin.do("GET", "", nil).Expect(t, 404, "not_found")
	call(srv, admin.u, "DELETE", "/admin/libraries/"+shared.ID, nil).Want(t, 204)
	if libs := libraries(erin); len(libs) != 0 {
		t.Errorf("Erin still has %+v", libs)
	}
	// An admin's deletes count for their own libraries too.
	if libs := libraries(admin); len(libs) != 1 {
		t.Errorf("the admin has %+v", libs)
	}
}

// A library's storage counts against its owner of record (PROTOCOL.md
// §18.3), whoever uploads it.
func TestUserQuota(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t, testutil.WithUserQuota(30))
	admin := newLib(t, srv, "admin-quota@example.com")
	promote(t, srv, admin.u)
	alice := newLib(t, srv, "alice-quota@example.com")
	bob := newLib(t, srv, "bob-quota@example.com")

	alice.upload(strings.Repeat("a", 20))
	var second payload.LibraryInfo
	call(srv, alice.u, "POST", "/libraries", map[string]string{"name": "Second"}).Want(t, 201).JSON(t, &second)
	addMember(alice, second.ID, "bob-quota@example.com", "writer").Want(t, 201)

	// Bob writes into Alice's library, so it's Alice's quota.
	asBob := bob.in(second)
	big := strings.Repeat("b", 11)
	e := asBob.do("PUT", "/blobs/"+contentHash(big), big, octetStream).Expect(t, 403, "quota_exceeded")
	if e.Details["scope"] != "owner" || e.Details["quota_bytes"] != float64(30) || e.Details["used_bytes"] != float64(20) {
		t.Errorf("details = %v", e.Details)
	}
	asBob.upload(strings.Repeat("c", 10)) // exactly fills it
	if a := account(t, srv, alice.u); a.UsedBytes != 30 || a.QuotaBytes != 30 {
		t.Errorf("Alice's account = %+v", a)
	}
	if a := account(t, srv, bob.u); a.UsedBytes != 0 {
		t.Errorf("Bob's account = %+v", a)
	}
	// Bob's own library is his own quota.
	bob.upload(big)

	// An admin raises Alice's.
	patchUser(srv, admin.u, alice.u.ID, map[string]any{"quota_bytes": 0}).Want(t, 200)
	asBob.upload(big)
	var u payload.AdminUser
	call(srv, admin.u, "GET", "/admin/users/"+alice.u.ID, nil).Want(t, 200).JSON(t, &u)
	if u.UsedBytes != 41 || u.EffectiveQuotaBytes != 0 {
		t.Errorf("Alice = %+v", u)
	}
}

// Uploads racing into several libraries of one owner can't, together,
// pass the owner's quota.
func TestUserQuotaRaces(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t, testutil.WithUserQuota(100))
	alice := newLib(t, srv, "alice-race@example.com")
	var second payload.LibraryInfo
	call(srv, alice.u, "POST", "/libraries", map[string]string{"name": "Second"}).Want(t, 201).JSON(t, &second)
	libs := []*lib{alice, alice.in(second)}

	var wg sync.WaitGroup
	var mu sync.Mutex
	stored, refused := 0, 0
	for i := range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			content := fmt.Sprintf("content-%02d", i) // 10 bytes
			resp := libs[i%2].do("PUT", "/blobs/"+contentHash(content), content, octetStream)
			mu.Lock()
			defer mu.Unlock()
			switch resp.Status {
			case 201:
				stored++
			case 403:
				refused++
			default:
				t.Errorf("upload: %d %s", resp.Status, resp.Body)
			}
		}()
	}
	wg.Wait()
	if stored != 10 || refused != 20 {
		t.Errorf("%d stored, %d refused; want 10 and 20", stored, refused)
	}
	if got := account(t, srv, alice.u).UsedBytes; got != 100 {
		t.Errorf("used_bytes = %d, want 100", got)
	}
}
