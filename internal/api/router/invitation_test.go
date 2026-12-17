package router_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"gosync/internal/api/dto"
	"gosync/internal/api/payload"
	"gosync/internal/api/service"
	"gosync/internal/models"
	"gosync/internal/testutil"
)

func register(srv *testutil.Server, email, invitation string, mods ...func(*testutil.Request)) *testutil.Response {
	body := map[string]string{"email": email, "password": testutil.Password, "name": "Invited"}
	if invitation != "" {
		body["invitation"] = invitation
	}
	r := testutil.Request{Method: "POST", Path: "/auth/register", Body: body}
	for _, m := range mods {
		m(&r)
	}
	return srv.API.Do(r)
}

func lookUp(srv *testutil.Server, token string) *testutil.Response {
	return srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/invitation", Body: map[string]string{"invitation": token}})
}

// signIn logs in an account made from an invitation.
func signIn(t *testing.T, srv *testutil.Server, email string) testutil.User {
	t.Helper()
	var tokens payload.AuthResponse
	login(srv, email, testutil.Password).Want(t, 200).JSON(t, &tokens)
	return testutil.User{Access: tokens.AccessToken, Refresh: tokens.RefreshToken}
}

func invite(t *testing.T, srv *testutil.Server, admin testutil.User, body map[string]any) payload.CreateInvitationResponse {
	t.Helper()
	var out payload.CreateInvitationResponse
	call(srv, admin, "POST", "/admin/invitations", body).Want(t, 201).JSON(t, &out)
	return out
}

func invitations(t *testing.T, srv *testutil.Server, admin testutil.User, q string) payload.ListInvitationsResponse {
	t.Helper()
	var out payload.ListInvitationsResponse
	call(srv, admin, "GET", "/admin/invitations?q="+q, nil).Want(t, 200).JSON(t, &out)
	return out
}

// With sign-up closed, as it is by default, accounts come from
// invitations (PROTOCOL.md §18.4).
func TestInviteOnly(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t, testutil.WithInviteOnly())

	var proto payload.ProtocolInfo
	srv.API.Do(testutil.Request{Method: "GET", Path: "/meta/protocol"}).Want(t, 200).JSON(t, &proto)
	if proto.OpenRegistration {
		t.Error("open_registration = true")
	}
	register(srv, "walk-in@example.com", "").Expect(t, 403, "registration_closed")

	// The first admin, as gosync-admin invites them.
	first, err := service.NewInvitationService(srv.DB, time.Hour, nil).
		Create(context.Background(), nil, dto.NewInvitation{Email: " Boss@Example.com ", Role: models.UserRoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	var found payload.InvitationLookupResponse
	lookUp(srv, first.Token).Want(t, 200).JSON(t, &found)
	if found.Email != "boss@example.com" || time.Until(found.ExpiresAt) < 59*time.Minute {
		t.Errorf("lookup = %+v", found)
	}
	register(srv, "someone-else@example.com", first.Token, invalid).Expect(t, 400, "invalid_request")
	register(srv, "BOSS@example.com", first.Token).Want(t, 201)
	register(srv, "boss@example.com", first.Token).Expect(t, 404, "invalid_invitation")
	lookUp(srv, first.Token).Expect(t, 404, "invalid_invitation")
	boss := signIn(t, srv, "boss@example.com")
	if a := account(t, srv, boss); a.Role != "admin" || a.Email != "boss@example.com" {
		t.Errorf("the first admin = %+v", a)
	}

	t.Run("an admin invites with a role and quota", func(t *testing.T) {
		inv := invite(t, srv, boss, map[string]any{"email": "Pat@Example.com", "quota_bytes": 500})
		if inv.Token == "" || inv.Invitation.Email != "pat@example.com" || inv.Invitation.Role != "user" ||
			inv.Invitation.QuotaBytes == nil || *inv.Invitation.QuotaBytes != 500 ||
			inv.Invitation.InvitedBy == nil || inv.Invitation.InvitedBy.Email != "boss@example.com" {
			t.Fatalf("invitation = %+v", inv)
		}
		if got := invitations(t, srv, boss, "pat"); got.Total != 1 || len(got.Invitations) != 1 || got.Invitations[0].ID != inv.Invitation.ID {
			t.Errorf("list = %+v", got)
		}
		if got := invitations(t, srv, boss, "nobody"); got.Total != 0 || len(got.Invitations) != 0 {
			t.Errorf("list for nobody = %+v", got)
		}

		// Inviting again replaces the link.
		again := invite(t, srv, boss, map[string]any{"email": "pat@example.com", "quota_bytes": 700})
		lookUp(srv, inv.Token).Expect(t, 404, "invalid_invitation")
		if got := invitations(t, srv, boss, "pat"); got.Total != 1 {
			t.Errorf("after inviting again: %+v", got)
		}

		register(srv, "pat@example.com", again.Token).Want(t, 201)
		pat := signIn(t, srv, "pat@example.com")
		if a := account(t, srv, pat); a.Role != "user" || a.QuotaBytes != 700 {
			t.Errorf("pat = %+v", a)
		}
		if got := invitations(t, srv, boss, "pat"); got.Total != 0 {
			t.Errorf("a used invitation is still listed: %+v", got)
		}
		call(srv, pat, "GET", "/admin/invitations", nil).Expect(t, 403, "forbidden")
		call(srv, pat, "POST", "/admin/invitations", map[string]any{"email": "x@example.com"}).Expect(t, 403, "forbidden")
	})

	t.Run("refusals", func(t *testing.T) {
		call(srv, boss, "POST", "/admin/invitations", map[string]any{"email": "BOSS@example.com"}).Expect(t, 409, "email_taken")
		call(srv, boss, "POST", "/admin/invitations", map[string]any{"email": "not an email"}, invalid).Expect(t, 400, "invalid_request")
		call(srv, boss, "POST", "/admin/invitations", map[string]any{"email": "r@example.com", "role": "owner"}, invalid).
			Expect(t, 400, "invalid_request")
		register(srv, "nobody@example.com", "not-a-token").Expect(t, 404, "invalid_invitation")
		lookUp(srv, "not-a-token").Expect(t, 404, "invalid_invitation")
	})

	t.Run("withdrawn", func(t *testing.T) {
		inv := invite(t, srv, boss, map[string]any{"email": "withdrawn@example.com"})
		call(srv, boss, "DELETE", "/admin/invitations/"+inv.Invitation.ID, nil).Want(t, 204)
		call(srv, boss, "DELETE", "/admin/invitations/"+inv.Invitation.ID, nil).Expect(t, 404, "not_found")
		register(srv, "withdrawn@example.com", inv.Token).Expect(t, 404, "invalid_invitation")
	})

	t.Run("expired", func(t *testing.T) {
		inv := invite(t, srv, boss, map[string]any{"email": "late@example.com"})
		if err := srv.DB.Exec(`UPDATE invitations SET expires_at = now() - interval '1 second' WHERE id = ?`, inv.Invitation.ID).Error; err != nil {
			t.Fatal(err)
		}
		lookUp(srv, inv.Token).Expect(t, 404, "invalid_invitation")
		register(srv, "late@example.com", inv.Token).Expect(t, 404, "invalid_invitation")
		if got := invitations(t, srv, boss, "late"); got.Total != 1 {
			t.Errorf("an expired invitation should stay listed: %+v", got)
		}
	})

	t.Run("used once, however many try at once", func(t *testing.T) {
		inv := invite(t, srv, boss, map[string]any{"email": "race@example.com"})
		var wg sync.WaitGroup
		statuses := make(chan int, 8)
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				statuses <- register(srv, "race@example.com", inv.Token, invalid).Status
			}()
		}
		wg.Wait()
		close(statuses)
		created := 0
		for s := range statuses {
			switch s {
			case 201:
				created++
			case 404, 409:
			default:
				t.Errorf("status %d", s)
			}
		}
		if created != 1 {
			t.Errorf("%d accounts made from one invitation", created)
		}
	})

	t.Run("an invitation outlives its admin", func(t *testing.T) {
		second := invite(t, srv, boss, map[string]any{"email": "second@example.com", "role": "admin"})
		register(srv, "second@example.com", second.Token).Want(t, 201)
		admin2 := signIn(t, srv, "second@example.com")
		inv := invite(t, srv, admin2, map[string]any{"email": "orphan@example.com"})
		var id struct{ ID string }
		call(srv, boss, "GET", "/admin/users?q=second@", nil).Want(t, 200)
		if err := srv.DB.Raw(`SELECT id FROM users WHERE email = 'second@example.com'`).Scan(&id).Error; err != nil {
			t.Fatal(err)
		}
		call(srv, boss, "DELETE", "/admin/users/"+id.ID, nil).Want(t, 200)
		got := invitations(t, srv, boss, "orphan")
		if len(got.Invitations) != 1 || got.Invitations[0].InvitedBy != nil {
			t.Errorf("after its admin went: %+v", got)
		}
		register(srv, "orphan@example.com", inv.Token).Want(t, 201)
	})
}

// With OPEN_REGISTRATION, anyone signs up, and invitations still set the
// role and quota.
func TestOpenRegistration(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	var proto payload.ProtocolInfo
	srv.API.Do(testutil.Request{Method: "GET", Path: "/meta/protocol"}).Want(t, 200).JSON(t, &proto)
	if !proto.OpenRegistration {
		t.Error("open_registration = false")
	}
	register(srv, "walk-in-open@example.com", "").Want(t, 201)

	admin := newLib(t, srv, "admin-open@example.com")
	promote(t, srv, admin.u)
	inv := invite(t, srv, admin.u, map[string]any{"email": "helper-open@example.com", "role": "admin"})
	register(srv, "helper-open@example.com", inv.Token).Want(t, 201)
	if a := account(t, srv, signIn(t, srv, "helper-open@example.com")); a.Role != "admin" {
		t.Errorf("role = %q, want admin", a.Role)
	}
}
