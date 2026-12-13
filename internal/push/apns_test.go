package push_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"gosync/internal/push"
	"gosync/internal/push/pushtest"
)

func TestSendFileProviderPush(t *testing.T) {
	apns := pushtest.New(t)
	c := apns.NewClient(t)
	lib := uuid.New()
	token := "aabbccddeeff00112233445566778899"
	if err := c.Send(context.Background(), push.Notification{
		Kind: push.KindFileProvider, Token: token, Environment: push.EnvSandbox, LibraryID: lib, HeadSeq: 7,
	}); err != nil {
		t.Fatal(err)
	}
	got := apns.Pushes()
	if len(got) != 1 {
		t.Fatalf("got %d pushes, want 1", len(got))
	}
	p := got[0]
	if p.Token != token || p.Proto != "HTTP/2.0" || p.Topic != pushtest.Topic+".pushkit.fileprovider" ||
		p.PushType != "fileprovider" || p.Priority != "10" || p.Issuer != pushtest.TeamID {
		t.Errorf("push = %+v", p)
	}
	if p.Body["container-identifier"] != push.WorkingSet || p.Body["domain"] != lib.String() {
		t.Errorf("body = %v", p.Body)
	}
}

func TestSendAppPush(t *testing.T) {
	apns := pushtest.New(t)
	c := apns.NewClient(t)
	lib := uuid.New()
	if err := c.Send(context.Background(), push.Notification{
		Kind: push.KindApp, Token: "0123456789abcdef0123", Environment: push.EnvProduction, LibraryID: lib, HeadSeq: 42,
	}); err != nil {
		t.Fatal(err)
	}
	p := apns.Pushes()[0]
	if p.Topic != pushtest.Topic || p.PushType != "background" || p.Priority != "5" {
		t.Errorf("push = %+v", p)
	}
	aps, _ := p.Body["aps"].(map[string]any)
	if aps["content-available"] != float64(1) || p.Body["library_id"] != lib.String() || p.Body["head_seq"] != float64(42) {
		t.Errorf("body = %v", p.Body)
	}
}

func TestSendErrors(t *testing.T) {
	apns := pushtest.New(t)
	c := apns.NewClient(t)
	cases := []struct {
		status            int
		reason            string
		gone, retry       bool
		retryAfterSeconds int
	}{
		{http.StatusGone, "Unregistered", true, false, 0},
		{http.StatusBadRequest, "BadDeviceToken", true, false, 0},
		{http.StatusBadRequest, "DeviceTokenNotForTopic", true, false, 0},
		{http.StatusBadRequest, "PayloadTooLarge", false, false, 0},
		{http.StatusTooManyRequests, "TooManyRequests", false, true, 0},
		{http.StatusServiceUnavailable, "ServiceUnavailable", false, true, 0},
		{http.StatusForbidden, "ExpiredProviderToken", false, true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			apns.Respond(func(string) (int, string) { return tc.status, tc.reason })
			err := c.Send(context.Background(), push.Notification{
				Kind: push.KindApp, Token: "00112233445566778899", Environment: push.EnvSandbox, LibraryID: uuid.New(),
			})
			var e *push.Error
			if !errors.As(err, &e) {
				t.Fatalf("err = %v, want *push.Error", err)
			}
			if e.Status != tc.status || e.Reason != tc.reason || e.TokenGone() != tc.gone || e.Retryable() != tc.retry {
				t.Errorf("err = %+v (gone %v, retryable %v)", e, e.TokenGone(), e.Retryable())
			}
		})
	}
}

func TestNewChecksTheKey(t *testing.T) {
	apns := pushtest.New(t)
	cfg := apns.Config()
	cfg.KeyPEM = []byte("not a key")
	if _, err := push.New(cfg); err == nil {
		t.Error("a bad key was accepted")
	}
	cfg = apns.Config()
	cfg.Topic = ""
	if _, err := push.New(cfg); err == nil {
		t.Error("a missing topic was accepted")
	}
}

func TestValidToken(t *testing.T) {
	for s, want := range map[string]bool{
		"aabbccddeeff00112233445566778899": true,
		"AABBCCDDEEFF00112233445566778899": true,
		"aabbcc":                           false, // too short
		"aabbccddeeff0011223344556677889":  false, // odd length
		"zzbbccddeeff00112233445566778899": false,
		"":                                 false,
	} {
		if push.ValidToken(s) != want {
			t.Errorf("ValidToken(%q) = %v, want %v", s, !want, want)
		}
	}
}
