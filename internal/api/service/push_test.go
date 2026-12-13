package service_test

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"gosync/internal/api/router"
	"gosync/internal/api/service"
	"gosync/internal/push/pushtest"
	"gosync/internal/testutil"
)

type pushEnv struct {
	t      *testing.T
	srv    *testutil.Server
	apns   *pushtest.Server
	pushes *service.PushService
}

func newPushEnv(t *testing.T, interval time.Duration) pushEnv {
	t.Helper()
	apns := pushtest.New(t)
	var pushes *service.PushService
	srv := testutil.NewServer(t, func(d *router.Deps) {
		pushes = service.NewPushService(d.DB)
		pushes.SetSender(apns.NewClient(t), interval)
		d.Pushes = pushes
	})
	return pushEnv{t: t, srv: srv, apns: apns, pushes: pushes}
}

func token(n int) string { return fmt.Sprintf("%032x", n+1) }

func (e pushEnv) setToken(u testutil.User, device, kind, tok string) {
	e.t.Helper()
	e.srv.API.Do(testutil.Request{Method: "PUT", Path: "/devices/" + device + "/push-tokens/" + kind, Token: u.Access,
		Body: map[string]string{"token": tok, "environment": "sandbox"}}).Expect(e.t, 204, "")
}

// write makes one change to u's library as device.
func (e pushEnv) write(u testutil.User, device string) {
	e.t.Helper()
	e.srv.API.Do(testutil.Request{Method: "POST", Path: "/libraries/" + u.LibraryID + "/directories", Token: u.Access,
		Headers: map[string]string{"X-Device-ID": device},
		Body:    map[string]string{"id": uuid.NewString(), "parent_id": u.RootID, "name": uuid.NewString()},
	}).Expect(e.t, 201, "")
}

func (e pushEnv) send() int {
	e.t.Helper()
	n, err := e.pushes.SendDue(context.Background(), 100)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func tokensOf(ps []pushtest.Push) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.PushType+":"+p.Token)
	}
	sort.Strings(out)
	return out
}

func TestPushOnWrite(t *testing.T) {
	t.Parallel()
	e := newPushEnv(t, 10*time.Millisecond)
	alice := e.srv.SignUp(t, "alice@example.com")
	bob := e.srv.SignUp(t, "bob@example.com")
	phone := e.srv.AddDevice(t, alice, "Phone")
	tablet := e.srv.AddDevice(t, alice, "Tablet")
	laptop := e.srv.AddDevice(t, alice, "Laptop")
	bobPhone := e.srv.AddDevice(t, bob, "Bob's phone")
	e.setToken(alice, phone, "fileprovider", token(1))
	e.setToken(alice, phone, "app", token(2))
	e.setToken(alice, tablet, "app", token(3))
	e.setToken(bob, bobPhone, "fileprovider", token(4))

	if n := e.send(); n != 0 {
		t.Fatalf("sent %d pushes before any write", n)
	}
	e.write(alice, laptop)
	if n := e.send(); n != 2 {
		t.Fatalf("pushed to %d devices, want 2 (phone, tablet)", n)
	}
	got := e.apns.Pushes()
	want := []string{"background:" + token(2), "background:" + token(3), "fileprovider:" + token(1)}
	if fmt.Sprint(tokensOf(got)) != fmt.Sprint(want) {
		t.Fatalf("pushes = %v, want %v", tokensOf(got), want)
	}
	for _, p := range got {
		switch p.PushType {
		case "fileprovider":
			if p.Body["domain"] != alice.LibraryID || p.Topic != pushtest.Topic+".pushkit.fileprovider" {
				t.Errorf("file provider push = %+v", p)
			}
		case "background":
			if p.Body["library_id"] != alice.LibraryID || p.Body["head_seq"] != float64(1) {
				t.Errorf("app push = %+v", p)
			}
		}
	}

	// The writing device isn't told of its own write.
	e.apns.Reset()
	time.Sleep(20 * time.Millisecond)
	e.write(alice, phone)
	if n := e.send(); n != 1 {
		t.Fatalf("pushed to %d devices, want 1 (tablet)", n)
	}
	if got := tokensOf(e.apns.Pushes()); fmt.Sprint(got) != fmt.Sprint([]string{"background:" + token(3)}) {
		t.Errorf("pushes = %v", got)
	}
	if n := e.send(); n != 0 {
		t.Errorf("sent %d more pushes", n)
	}
}

func TestPushCoalesces(t *testing.T) {
	t.Parallel()
	e := newPushEnv(t, time.Second)
	u := e.srv.SignUp(t, "a@example.com")
	phone := e.srv.AddDevice(t, u, "Phone")
	laptop := e.srv.AddDevice(t, u, "Laptop")
	e.setToken(u, phone, "app", token(1))

	e.write(u, laptop)
	start := time.Now()
	if n := e.send(); n != 1 {
		t.Fatalf("first write: %d pushes, want 1", n)
	}
	for range 3 {
		e.write(u, laptop)
	}
	if n := e.send(); n != 0 {
		t.Fatalf("writes within the interval: %d pushes, want 0 for now", n)
	}
	time.Sleep(time.Second - time.Since(start) + 100*time.Millisecond)
	if n := e.send(); n != 1 {
		t.Fatalf("after the interval: %d pushes, want 1", n)
	}
	got := e.apns.Pushes()
	if len(got) != 2 || got[1].Body["head_seq"] != float64(4) {
		t.Errorf("pushes = %+v, want the second at head_seq 4", got)
	}
	if n := e.send(); n != 0 {
		t.Errorf("sent %d more pushes", n)
	}
}

func TestPushSentOnceAcrossInstances(t *testing.T) {
	t.Parallel()
	apns := pushtest.New(t)
	var pushes []*service.PushService
	var mu sync.Mutex
	cluster := testutil.NewCluster(t, 2, func(d *router.Deps) {
		p := service.NewPushService(d.DB)
		p.SetSender(apns.NewClient(t), 200*time.Millisecond)
		d.Pushes = p
		mu.Lock()
		pushes = append(pushes, p)
		mu.Unlock()
	})
	e := pushEnv{t: t, srv: cluster[0], apns: apns}
	u := e.srv.SignUp(t, "a@example.com")
	laptop := e.srv.AddDevice(t, u, "Laptop")
	const devices = 30
	for i := range devices {
		e.setToken(u, e.srv.AddDevice(t, u, fmt.Sprint("phone ", i)), "app", token(i))
	}

	for round := 1; round <= 2; round++ {
		apns.Reset()
		e.write(u, laptop)
		// Both instances send at once, until neither finds anything due.
		var total atomic.Int64
		var wg sync.WaitGroup
		for _, p := range pushes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					n, err := p.SendDue(context.Background(), 7)
					if err != nil {
						t.Error(err)
						return
					}
					total.Add(int64(n))
					if n == 0 {
						return
					}
				}
			}()
		}
		wg.Wait()
		got := tokensOf(apns.Pushes())
		seen := map[string]bool{}
		for _, tok := range got {
			if seen[tok] {
				t.Errorf("round %d: %s pushed twice", round, tok)
			}
			seen[tok] = true
		}
		if len(got) != devices || total.Load() != devices {
			t.Errorf("round %d: %d pushes (%d counted), want %d", round, len(got), total.Load(), devices)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func TestPushRetriesAndDropsGoneTokens(t *testing.T) {
	t.Parallel()
	e := newPushEnv(t, 10*time.Millisecond)
	u := e.srv.SignUp(t, "a@example.com")
	phone := e.srv.AddDevice(t, u, "Phone")
	old := e.srv.AddDevice(t, u, "Old phone")
	laptop := e.srv.AddDevice(t, u, "Laptop")
	e.setToken(u, phone, "app", token(1))
	e.setToken(u, old, "app", token(2))

	var calls atomic.Int64
	e.apns.Respond(func(tok string) (int, string) {
		switch {
		case tok == token(2):
			return http.StatusGone, "Unregistered"
		case calls.Add(1) == 1:
			return http.StatusServiceUnavailable, "ServiceUnavailable"
		}
		return http.StatusOK, ""
	})
	e.write(u, laptop)
	if n := e.send(); n != 0 {
		t.Fatalf("pushed to %d devices, want 0 (one unavailable, one gone)", n)
	}
	var left []string
	e.srv.DB.Raw(`SELECT token FROM push_tokens ORDER BY token`).Scan(&left)
	if fmt.Sprint(left) != fmt.Sprint([]string{token(1)}) {
		t.Errorf("tokens left = %v, want only the phone's", left)
	}
	if n := e.send(); n != 0 {
		t.Fatalf("retry came early: %d pushes", n)
	}
	time.Sleep(1100 * time.Millisecond) // the first retry waits 1 s
	if n := e.send(); n != 1 {
		t.Fatalf("retry: pushed to %d devices, want 1", n)
	}
	if got := tokensOf(e.apns.Pushes()); fmt.Sprint(got) != fmt.Sprint([]string{"background:" + token(1)}) {
		t.Errorf("pushes = %v", got)
	}
}

func TestPushStopsForRevokedDevices(t *testing.T) {
	t.Parallel()
	e := newPushEnv(t, 10*time.Millisecond)
	u := e.srv.SignUp(t, "a@example.com")
	phone := e.srv.AddDevice(t, u, "Phone")
	laptop := e.srv.AddDevice(t, u, "Laptop")
	e.setToken(u, phone, "fileprovider", token(1))
	e.write(u, laptop) // queued, not yet sent

	e.srv.API.Do(testutil.Request{Method: "DELETE", Path: "/devices/" + phone, Token: u.Access}).Expect(t, 204, "")
	var rows int64
	e.srv.DB.Raw(`SELECT (SELECT count(*) FROM push_tokens) + (SELECT count(*) FROM push_outbox)`).Scan(&rows)
	if rows != 0 {
		t.Errorf("%d token and outbox rows left after revoking", rows)
	}
	e.write(u, laptop)
	if n := e.send(); n != 0 || len(e.apns.Pushes()) != 0 {
		t.Errorf("pushed to a revoked device")
	}
	e.srv.API.Do(testutil.Request{Method: "PUT", Path: "/devices/" + phone + "/push-tokens/app", Token: u.Access,
		Body: map[string]string{"token": token(1), "environment": "sandbox"}}).Expect(t, 403, "device_revoked")
}

func TestPushTokenEndpoints(t *testing.T) {
	t.Parallel()
	e := newPushEnv(t, 10*time.Millisecond)
	alice := e.srv.SignUp(t, "alice@example.com")
	bob := e.srv.SignUp(t, "bob@example.com")
	first := e.srv.AddDevice(t, alice, "First install")
	second := e.srv.AddDevice(t, alice, "Second install")
	laptop := e.srv.AddDevice(t, alice, "Laptop")
	path := "/devices/" + first + "/push-tokens/"

	t.Run("validation", func(t *testing.T) {
		put := func(kind string, body map[string]string) testutil.Request {
			return testutil.Request{Method: "PUT", Path: path + kind, Token: alice.Access, Body: body, Invalid: true}
		}
		e.srv.API.Do(put("email", map[string]string{"token": token(1), "environment": "sandbox"})).Expect(t, 400, "invalid_request")
		e.srv.API.Do(put("app", map[string]string{"token": "not hex", "environment": "sandbox"})).Expect(t, 400, "invalid_request")
		e.srv.API.Do(put("app", map[string]string{"token": token(1), "environment": "staging"})).Expect(t, 400, "invalid_request")
		e.srv.API.Do(put("app", map[string]string{"environment": "sandbox"})).Expect(t, 400, "invalid_request")
		e.srv.API.Do(testutil.Request{Method: "PUT", Path: path + "app", Token: bob.Access,
			Body: map[string]string{"token": token(1), "environment": "sandbox"}}).Expect(t, 404, "not_found")
	})

	t.Run("a token moves to the install that registers it", func(t *testing.T) {
		e.setToken(alice, first, "app", token(1))
		e.setToken(alice, first, "app", token(1)) // idempotent
		e.setToken(alice, second, "app", token(1))
		e.write(alice, laptop)
		if n := e.send(); n != 1 {
			t.Fatalf("pushed to %d devices, want 1", n)
		}
		var owner []string
		e.srv.DB.Raw(`SELECT device_id::text FROM push_tokens`).Scan(&owner)
		if fmt.Sprint(owner) != fmt.Sprint([]string{second}) {
			t.Errorf("token held by %v, want %s", owner, second)
		}
	})

	t.Run("delete", func(t *testing.T) {
		del := testutil.Request{Method: "DELETE", Path: "/devices/" + second + "/push-tokens/app", Token: alice.Access}
		e.srv.API.Do(del).Expect(t, 204, "")
		e.srv.API.Do(del).Expect(t, 204, "")
		e.apns.Reset()
		time.Sleep(20 * time.Millisecond)
		e.write(alice, laptop)
		if n := e.send(); n != 0 {
			t.Errorf("pushed after the token was deleted")
		}
	})
}
