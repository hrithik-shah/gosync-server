package router_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"gosync/internal/api/dto"
	"gosync/internal/api/payload"
	"gosync/internal/api/service"
	"gosync/internal/mail"
	"gosync/internal/models"
	"gosync/internal/testutil"
)

// emailed returns the newest message sent to address, failing the test
// if there is none, or if want is given and there are a different number.
func emailed(t *testing.T, box *mail.Memory, address string, want ...int) mail.Message {
	t.Helper()
	msgs := box.To(address)
	if len(want) > 0 && len(msgs) != want[0] {
		t.Fatalf("%d emails to %s, want %d: %+v", len(msgs), address, want[0], msgs)
	}
	if len(msgs) == 0 {
		t.Fatalf("no email to %s", address)
	}
	return msgs[len(msgs)-1]
}

var (
	inviteLink  = regexp.MustCompile(regexp.QuoteMeta(testutil.EmailPublicURL) + `/#/invite/([A-Za-z0-9_-]{43})\n`)
	confirmLink = regexp.MustCompile(regexp.QuoteMeta(testutil.EmailPublicURL) + `/#/verify/([A-Za-z0-9_-]{43})\n`)
	signInCode  = regexp.MustCompile(`code: (\d{6})$`)
)

func match(t *testing.T, re *regexp.Regexp, s string) string {
	t.Helper()
	m := re.FindStringSubmatch(s)
	if m == nil {
		t.Fatalf("%v not found in %q", re, s)
	}
	return m[1]
}

// member makes an account from an invitation, so its address is
// confirmed, and signs it in.
func member(t *testing.T, srv *testutil.Server, email string) testutil.User {
	t.Helper()
	link, err := service.NewInvitationService(srv.DB, time.Hour, nil).
		Create(context.Background(), nil, dto.NewInvitation{Email: email})
	if err != nil {
		t.Fatal(err)
	}
	var reg payload.RegisterResponse
	register(srv, email, link.Token).Want(t, 201).JSON(t, &reg)
	u := signIn(t, srv, email)
	u.ID = reg.ID
	return u
}

func adminMember(t *testing.T, srv *testutil.Server, email string) testutil.User {
	t.Helper()
	u := member(t, srv, email)
	promote(t, srv, u)
	return u
}

func protocol(t *testing.T, srv *testutil.Server) payload.ProtocolInfo {
	t.Helper()
	var p payload.ProtocolInfo
	srv.API.Do(testutil.Request{Method: "GET", Path: "/meta/protocol"}).Want(t, 200).JSON(t, &p)
	return p
}

func signUpByEmail(srv *testutil.Server, email string) *testutil.Response {
	return srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/signup", Body: map[string]string{"email": email}})
}

func confirm(srv *testutil.Server, token string) *testutil.Response {
	return srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/verify-email", Body: map[string]string{"token": token}})
}

func answer(srv *testutil.Server, challenge, code string, mods ...func(*testutil.Request)) *testutil.Response {
	r := testutil.Request{Method: "POST", Path: "/auth/login/code",
		Body: map[string]any{"challenge": challenge, "code": code}}
	for _, m := range mods {
		m(&r)
	}
	return srv.API.Do(r)
}

// challenged signs in an account that needs a code, and returns the
// challenge and the code emailed for it.
func challenged(t *testing.T, srv *testutil.Server, box *mail.Memory, email string) (string, string) {
	t.Helper()
	var ch payload.ChallengeResponse
	login(srv, email, testutil.Password).Want(t, 202).JSON(t, &ch)
	if ch.Challenge == "" || ch.ExpiresIn != int64(service.SignInCodeTTL/time.Second) {
		t.Fatalf("challenge = %+v", ch)
	}
	return ch.Challenge, match(t, signInCode, emailed(t, box, email).Subject)
}

// Where anyone may sign up and the server has email, signing up starts
// with an emailed link: an invitation the person asks for (§18.5).
func TestSignUpByEmail(t *testing.T) {
	t.Parallel()
	box := &mail.Memory{}
	srv := testutil.NewServer(t, testutil.WithEmail(box))
	if p := protocol(t, srv); !p.OpenRegistration || !p.Email || p.TwoFactorRequired {
		t.Errorf("protocol = %+v", p)
	}

	register(srv, "walk-in@example.com", "").Expect(t, 403, "email_link_required")
	signUpByEmail(srv, "not an address").Expect(t, 400, "invalid_request")

	signUpByEmail(srv, "New@Example.com").Want(t, 202)
	msg := emailed(t, box, "new@example.com", 1)
	if msg.Subject != "Finish signing up for gosync" || !strings.Contains(msg.Body, "web.example") {
		t.Errorf("email = %+v", msg)
	}
	token := match(t, inviteLink, msg.Body)

	// It's an invitation, listed for admins as asked for by email.
	admin := adminMember(t, srv, "boss@example.com")
	list := invitations(t, srv, admin, "new@")
	if list.Total != 1 || !list.Invitations[0].SelfSignup || list.Invitations[0].InvitedBy != nil ||
		list.Invitations[0].Role != "user" {
		t.Errorf("invitations = %+v", list)
	}
	if exp := list.Invitations[0].ExpiresAt; exp.Sub(time.Now()) > service.SignUpLinkTTL || exp.Sub(time.Now()) < service.SignUpLinkTTL-time.Minute {
		t.Errorf("expires_at = %v, want in %v", exp, service.SignUpLinkTTL)
	}

	// Asking again sends a new link; the old one stops working.
	signUpByEmail(srv, "new@example.com").Want(t, 202)
	newer := match(t, inviteLink, emailed(t, box, "new@example.com", 2).Body)
	lookUp(srv, token).Expect(t, 404, "invalid_invitation")
	var who payload.InvitationLookupResponse
	lookUp(srv, newer).Want(t, 200).JSON(t, &who)
	if who.Email != "new@example.com" {
		t.Errorf("lookup = %+v", who)
	}
	register(srv, "new@example.com", newer).Want(t, 201)
	signIn(t, srv, "new@example.com") // confirmed by the link: no email_unverified

	// An address with an account is told so; the answer is the same.
	signUpByEmail(srv, "new@example.com").Want(t, 202)
	if msg := emailed(t, box, "new@example.com", 3); msg.Subject != "Signing up for gosync" ||
		inviteLink.MatchString(msg.Body) || !strings.Contains(msg.Body, "already has an account") {
		t.Errorf("email = %+v", msg)
	}

	// Past the per-address limit the answer is the same, and nothing is sent.
	for range 3 {
		signUpByEmail(srv, "flood@example.com").Want(t, 202)
	}
	signUpByEmail(srv, "flood@example.com").Want(t, 202)
	emailed(t, box, "flood@example.com", 3)
}

// A sign-up by email for an address an admin invited keeps that
// invitation's role and quota.
func TestSignUpByEmailKeepsInvitation(t *testing.T) {
	t.Parallel()
	box := &mail.Memory{}
	srv := testutil.NewServer(t, testutil.WithEmail(box))
	admin := adminMember(t, srv, "boss@example.com")

	out := invite(t, srv, admin, map[string]any{"email": "deputy@example.com", "role": "admin", "quota_bytes": 5})
	if !out.Emailed {
		t.Error("emailed = false")
	}
	msg := emailed(t, box, "deputy@example.com", 1)
	if msg.Subject != "You're invited to gosync" || match(t, inviteLink, msg.Body) != out.Token ||
		!strings.Contains(msg.Body, "Invited invited you") || !strings.Contains(msg.Body, "7 days") {
		t.Errorf("email = %+v", msg)
	}

	signUpByEmail(srv, "deputy@example.com").Want(t, 202)
	token := match(t, inviteLink, emailed(t, box, "deputy@example.com", 2).Body)
	lookUp(srv, out.Token).Expect(t, 404, "invalid_invitation")
	list := invitations(t, srv, admin, "deputy")
	if inv := list.Invitations[0]; inv.SelfSignup || inv.InvitedBy == nil || inv.Role != "admin" {
		t.Errorf("invitation = %+v", inv)
	}
	var reg payload.RegisterResponse
	register(srv, "deputy@example.com", token).Want(t, 201).JSON(t, &reg)
	if u := adminUser(t, srv, admin, reg.ID); u.Role != "admin" || u.QuotaBytes == nil || *u.QuotaBytes != 5 || !u.EmailVerified {
		t.Errorf("user = %+v", u)
	}
}

func TestSignUpByEmailNeedsOpenSignUpAndEmail(t *testing.T) {
	t.Parallel()
	box := &mail.Memory{}
	closed := testutil.NewServer(t, testutil.WithEmail(box), testutil.WithInviteOnly())
	signUpByEmail(closed, "a@example.com").Expect(t, 403, "registration_closed")
	register(closed, "a@example.com", "").Expect(t, 403, "registration_closed")
	if p := protocol(t, closed); p.OpenRegistration || !p.Email {
		t.Errorf("protocol = %+v", p)
	}

	noEmail := testutil.NewServer(t)
	signUpByEmail(noEmail, "a@example.com").Expect(t, 409, "email_disabled")
	register(noEmail, "a@example.com", "").Want(t, 201)
	if p := protocol(t, noEmail); p.Email || p.TwoFactorRequired {
		t.Errorf("protocol = %+v", p)
	}
	if box.Count() != 0 {
		t.Errorf("%d emails", box.Count())
	}
}

// Where sending fails, nothing changes, and the answer says so.
func TestEmailFailures(t *testing.T) {
	t.Parallel()
	box := &mail.Memory{}
	srv := testutil.NewServer(t, testutil.WithEmail(box))
	admin := adminMember(t, srv, "boss@example.com")
	other := member(t, srv, "other@example.com")
	call(srv, other, "PATCH", "/account", map[string]any{"two_factor": true, "password": testutil.Password}).Want(t, 200)
	box.SetFail(errors.New("smtp: 451 try later"))

	signUpByEmail(srv, "new@example.com").Expect(t, 503, "unavailable")
	if list := invitations(t, srv, admin, "new@"); list.Total != 0 {
		t.Errorf("an invitation was made: %+v", list)
	}
	login(srv, "other@example.com", testutil.Password).Expect(t, 503, "unavailable")
	patchUser(srv, admin, other.ID, map[string]any{"email": "moved@example.com"}).Expect(t, 503, "unavailable")
	if u := adminUser(t, srv, admin, other.ID); u.PendingEmail != nil || u.Email != "other@example.com" {
		t.Errorf("user = %+v", u)
	}
	// An invitation is still made, for the admin to pass on.
	if out := invite(t, srv, admin, map[string]any{"email": "guest@example.com"}); out.Emailed || out.Token == "" {
		t.Errorf("invitation = %+v", out)
	}
}

// An account whose address isn't confirmed (it signed up while the
// server had no email) confirms it before signing in.
func TestConfirmEmailToSignIn(t *testing.T) {
	t.Parallel()
	box := &mail.Memory{}
	srv := testutil.NewServer(t, testutil.WithEmail(box))
	admin := adminMember(t, srv, "boss@example.com")
	u := member(t, srv, "old@example.com")
	if err := srv.DB.Exec(`UPDATE users SET email_verified_at = NULL WHERE id = ?`, u.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got := adminUser(t, srv, admin, u.ID); got.EmailVerified {
		t.Error("email_verified = true")
	}

	login(srv, "old@example.com", "wrong password").Expect(t, 401, "unauthorized")
	if box.Count() != 0 {
		t.Fatal("emailed before the password was right")
	}
	login(srv, "old@example.com", testutil.Password).Expect(t, 403, "email_unverified")
	first := match(t, confirmLink, emailed(t, box, "old@example.com", 1).Body)
	login(srv, "old@example.com", testutil.Password).Expect(t, 403, "email_unverified")
	token := match(t, confirmLink, emailed(t, box, "old@example.com", 2).Body)
	confirm(srv, first).Expect(t, 404, "invalid_link") // replaced

	var out payload.VerifyEmailResponse
	confirm(srv, token).Want(t, 200).JSON(t, &out)
	if out.Email != "old@example.com" {
		t.Errorf("email = %q", out.Email)
	}
	confirm(srv, token).Expect(t, 404, "invalid_link")
	confirm(srv, "no-such-token").Expect(t, 404, "invalid_link")
	signIn(t, srv, "old@example.com")
	if got := adminUser(t, srv, admin, u.ID); !got.EmailVerified {
		t.Error("email_verified = false")
	}

	// Expired links don't work.
	if err := srv.DB.Exec(`UPDATE users SET email_verified_at = NULL WHERE id = ?`, u.ID).Error; err != nil {
		t.Fatal(err)
	}
	login(srv, "old@example.com", testutil.Password).Expect(t, 403, "email_unverified")
	token = match(t, confirmLink, emailed(t, box, "old@example.com", 3).Body)
	srv.DB.Exec(`UPDATE email_confirmations SET expires_at = now() - interval '1 second'`)
	confirm(srv, token).Expect(t, 404, "invalid_link")
}

// Where the server has email, an admin's new address for an account
// takes over only once confirmed.
func TestAdminChangesEmail(t *testing.T) {
	t.Parallel()
	box := &mail.Memory{}
	srv := testutil.NewServer(t, testutil.WithEmail(box))
	admin := adminMember(t, srv, "boss@example.com")
	u := member(t, srv, "before@example.com")
	member(t, srv, "taken@example.com")

	patchUser(srv, admin, u.ID, map[string]any{"email": "Taken@example.com"}).Expect(t, 409, "email_taken")
	var got payload.AdminUser
	patchUser(srv, admin, u.ID, map[string]any{"email": "After@Example.com", "name": "Renamed"}).Want(t, 200).JSON(t, &got)
	if got.Email != "before@example.com" || got.PendingEmail == nil || *got.PendingEmail != "after@example.com" ||
		got.Name != "Renamed" || !got.EmailVerified {
		t.Errorf("user = %+v", got)
	}
	msg := emailed(t, box, "after@example.com", 1)
	if !strings.Contains(msg.Body, "An admin changed") {
		t.Errorf("email = %+v", msg)
	}
	token := match(t, confirmLink, msg.Body)
	signIn(t, srv, "before@example.com") // still the address
	login(srv, "after@example.com", testutil.Password).Expect(t, 401, "unauthorized")

	var out payload.VerifyEmailResponse
	confirm(srv, token).Want(t, 200).JSON(t, &out)
	if out.Email != "after@example.com" {
		t.Errorf("email = %q", out.Email)
	}
	signIn(t, srv, "after@example.com")
	login(srv, "before@example.com", testutil.Password).Expect(t, 401, "unauthorized")
	if got := adminUser(t, srv, admin, u.ID); got.Email != "after@example.com" || got.PendingEmail != nil {
		t.Errorf("user = %+v", got)
	}

	// Someone else took the address before the link was opened.
	patchUser(srv, admin, u.ID, map[string]any{"email": "race@example.com"}).Want(t, 200)
	token = match(t, confirmLink, emailed(t, box, "race@example.com", 1).Body)
	member(t, srv, "race@example.com")
	confirm(srv, token).Expect(t, 409, "email_taken")

	// Without email, it changes at once, confirmed by the admin.
	plain := testutil.NewServer(t)
	plainAdmin := plain.SignUp(t, "boss@example.com")
	promote(t, plain, plainAdmin)
	walkIn := plain.SignUp(t, "walk-in@example.com")
	if got := adminUser(t, plain, plainAdmin, walkIn.ID); got.EmailVerified {
		t.Error("a walk-in sign-up without email counts as confirmed")
	}
	patchUser(plain, plainAdmin, walkIn.ID, map[string]any{"email": "moved@example.com"}).Want(t, 200).JSON(t, &got)
	if got.Email != "moved@example.com" || got.PendingEmail != nil || !got.EmailVerified {
		t.Errorf("user = %+v", got)
	}
}

// Sign-in codes (§18.6): an account turns them on with its password,
// and then signs in with a code emailed to it.
func TestSignInCodes(t *testing.T) {
	t.Parallel()
	box := &mail.Memory{}
	srv := testutil.NewServer(t, testutil.WithEmail(box))
	u := member(t, srv, "careful@example.com")
	if a := account(t, srv, u); a.TwoFactor {
		t.Error("two_factor = true")
	}

	set := func(on bool, password string) *testutil.Response {
		return call(srv, u, "PATCH", "/account", map[string]any{"two_factor": on, "password": password})
	}
	set(true, "wrong password").Expect(t, 403, "wrong_password")
	var a payload.AccountResponse
	set(true, testutil.Password).Want(t, 200).JSON(t, &a)
	if !a.TwoFactor {
		t.Error("two_factor = false")
	}
	// The session goes on; codes are for signing in.
	account(t, srv, u)

	login(srv, "careful@example.com", "wrong password").Expect(t, 401, "unauthorized")
	challenge, code := challenged(t, srv, box, "careful@example.com")
	msg := emailed(t, box, "careful@example.com", 1)
	if !strings.Contains(msg.Body, code) || !strings.Contains(msg.Body, "10 minutes") {
		t.Errorf("email = %+v", msg)
	}
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	e := answer(srv, challenge, wrong).Expect(t, 401, "unauthorized")
	if e.Details["reason"] != "invalid_code" || e.Details["attempts_left"] != float64(4) {
		t.Errorf("details = %v", e.Details)
	}
	var tokens payload.AuthResponse
	answer(srv, challenge, code[:3]+" "+code[3:]).Want(t, 200).JSON(t, &tokens)
	if tokens.AccessToken == "" || tokens.RefreshToken == "" {
		t.Errorf("tokens = %+v", tokens)
	}
	e = answer(srv, challenge, code).Expect(t, 401, "unauthorized")
	if e.Details["reason"] != "invalid_challenge" {
		t.Errorf("used challenge: details = %v", e.Details)
	}
	// Refreshing needs no code.
	srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/refresh",
		Body: map[string]string{"refresh_token": tokens.RefreshToken}}).Want(t, 200)

	// Five wrong codes and the challenge is gone.
	challenge, code = challenged(t, srv, box, "careful@example.com")
	for i := range service.SignInCodeAttempts {
		e := answer(srv, challenge, wrong).Expect(t, 401, "unauthorized")
		if want := "invalid_code"; i == service.SignInCodeAttempts-1 {
			if e.Details["reason"] != "invalid_challenge" {
				t.Errorf("last wrong code: details = %v", e.Details)
			}
		} else if e.Details["reason"] != want {
			t.Errorf("wrong code %d: details = %v", i, e.Details)
		}
	}
	answer(srv, challenge, code).Expect(t, 401, "unauthorized")

	// An expired one, too.
	challenge, code = challenged(t, srv, box, "careful@example.com")
	srv.DB.Exec(`UPDATE sign_in_challenges SET expires_at = now() - interval '1 second'`)
	answer(srv, challenge, code).Expect(t, 401, "unauthorized")

	// Browsers get the refresh token in the cookie, as from login.
	challenge, code = challenged(t, srv, box, "careful@example.com")
	resp := answer(srv, challenge, code, func(r *testutil.Request) {
		r.Body.(map[string]any)["refresh_in_cookie"] = true
	}).Want(t, 200)
	var inCookie payload.AuthResponse
	resp.JSON(t, &inCookie)
	if inCookie.RefreshToken != "" || inCookie.AccessToken == "" || !strings.Contains(resp.Header.Get("Set-Cookie"), "gosync_refresh=") {
		t.Errorf("cookie mode: body %s, Set-Cookie %q", resp.Body, resp.Header.Get("Set-Cookie"))
	}

	// Disabled between the password and the code.
	admin := adminMember(t, srv, "boss@example.com")
	challenge, code = challenged(t, srv, box, "careful@example.com")
	patchUser(srv, admin, u.ID, map[string]any{"disabled": true}).Want(t, 200)
	answer(srv, challenge, code).Expect(t, 403, "account_disabled")
	patchUser(srv, admin, u.ID, map[string]any{"disabled": false}).Want(t, 200)

	// An admin can turn them off for someone who lost their email.
	var got payload.AdminUser
	patchUser(srv, admin, u.ID, map[string]any{"two_factor": false}).Want(t, 200).JSON(t, &got)
	if got.TwoFactor {
		t.Error("two_factor = true")
	}
	signIn(t, srv, "careful@example.com")

	// Off again, with the password.
	set(true, testutil.Password).Want(t, 200)
	set(false, testutil.Password).Want(t, 200).JSON(t, &a)
	if a.TwoFactor {
		t.Error("two_factor = true")
	}
}

// Codes are emailed only so often per account.
func TestSignInCodeEmailLimit(t *testing.T) {
	t.Parallel()
	box := &mail.Memory{}
	srv := testutil.NewServer(t, testutil.WithEmail(box), testutil.WithRequireTwoFactor())
	member := func(email string) {
		link, err := service.NewInvitationService(srv.DB, time.Hour, nil).
			Create(context.Background(), nil, dto.NewInvitation{Email: email})
		if err != nil {
			t.Fatal(err)
		}
		register(srv, email, link.Token).Want(t, 201)
	}
	member("busy@example.com")
	for range 10 {
		login(srv, "busy@example.com", testutil.Password).Want(t, 202)
	}
	e := login(srv, "busy@example.com", testutil.Password).Expect(t, 429, "rate_limited")
	if e.Details["scope"] != "email" {
		t.Errorf("details = %v", e.Details)
	}
	emailed(t, box, "busy@example.com", 10)
}

// REQUIRE_TWO_FACTOR asks every account for a code.
func TestRequireTwoFactor(t *testing.T) {
	t.Parallel()
	box := &mail.Memory{}
	srv := testutil.NewServer(t, testutil.WithEmail(box), testutil.WithRequireTwoFactor())
	if p := protocol(t, srv); !p.TwoFactorRequired {
		t.Errorf("protocol = %+v", p)
	}
	link, err := service.NewInvitationService(srv.DB, time.Hour, nil).
		Create(context.Background(), nil, dto.NewInvitation{Email: "everyone@example.com", Role: models.UserRoleUser})
	if err != nil {
		t.Fatal(err)
	}
	register(srv, "everyone@example.com", link.Token).Want(t, 201)
	challenge, code := challenged(t, srv, box, "everyone@example.com")
	var tokens payload.AuthResponse
	answer(srv, challenge, code).Want(t, 200).JSON(t, &tokens)
	u := testutil.User{Access: tokens.AccessToken}
	if a := account(t, srv, u); a.TwoFactor {
		t.Error("the account's own choice changed")
	}
	call(srv, u, "PATCH", "/account", map[string]any{"two_factor": false, "password": testutil.Password}).
		Expect(t, 409, "two_factor_required")
	call(srv, u, "PATCH", "/account", map[string]any{"two_factor": true, "password": testutil.Password}).Want(t, 200)
}

// Without email, codes can't be turned on, and an account that had them
// signs in with its password.
func TestSignInCodesWithoutEmail(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	u := srv.SignUp(t, "plain@example.com")
	admin := srv.SignUp(t, "boss@example.com")
	promote(t, srv, admin)
	call(srv, u, "PATCH", "/account", map[string]any{"two_factor": true, "password": testutil.Password}).
		Expect(t, 409, "email_disabled")
	patchUser(srv, admin, u.ID, map[string]any{"two_factor": true}).Expect(t, 409, "email_disabled")

	if err := srv.DB.Exec(`UPDATE users SET two_factor = true WHERE id = ?`, u.ID).Error; err != nil {
		t.Fatal(err)
	}
	signIn(t, srv, "plain@example.com")
	call(srv, u, "PATCH", "/account", map[string]any{"two_factor": false, "password": testutil.Password}).Want(t, 200)
}
