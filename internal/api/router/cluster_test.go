package router_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"gosync/internal/api/router"
	"gosync/internal/api/service"
	"gosync/internal/testutil"
)

// watchHeads opens a watch stream on srv and returns a channel of the
// head_seq values it sends.
func watchHeads(t *testing.T, srv *testutil.Server, l *lib) <-chan int64 {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/v1/libraries/"+l.u.LibraryID+"/sync/watch", nil)
	req.Header.Set("Authorization", "Bearer "+l.u.Access)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("watch: status %d", resp.StatusCode)
	}
	heads := make(chan int64, 16)
	go func() {
		defer resp.Body.Close()
		lines := bufio.NewReader(resp.Body)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				close(heads)
				return
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				var msg struct {
					HeadSeq int64 `json:"head_seq"`
				}
				if json.Unmarshal([]byte(data), &msg) == nil {
					heads <- msg.HeadSeq
				}
			}
		}
	}()
	return heads
}

func waitHead(t *testing.T, heads <-chan int64, want int64) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case h, ok := <-heads:
			if !ok {
				t.Fatalf("watch stream ended before head %d", want)
			}
			if h >= want {
				return
			}
		case <-deadline:
			t.Fatalf("no head >= %d within 10s", want)
		}
	}
}

// onInstance is l, talking to another server instance.
func (l *lib) onInstance(srv *testutil.Server) *lib {
	return &lib{t: l.t, srv: srv, u: l.u, device: l.device}
}

// A watch stream on one instance hears writes made on another, and still
// does after its listener's database connection drops.
func TestLiveUpdatesAcrossInstances(t *testing.T) {
	t.Parallel()
	nodes := testutil.NewCluster(t, 2)
	a := newLib(t, nodes[0], "cluster-watch@example.com")
	b := a.onInstance(nodes[1])

	heads := watchHeads(t, nodes[0], a)
	waitHead(t, heads, 0)
	b.mkdir(a.u.RootID, "made on b")
	waitHead(t, heads, 1)

	// Kill both instances' listener connections. Writes while they
	// reconnect are announced by the catch-up after reconnecting.
	var killed int
	nodes[0].DB.Raw(`SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity
		WHERE application_name = ? AND datname = current_database()`, service.ListenerName).Scan(&killed)
	if killed != 2 {
		t.Fatalf("terminated %d listener connections, want 2", killed)
	}
	b.mkdir(a.u.RootID, "made while reconnecting")
	waitHead(t, heads, 2)
	b.mkdir(a.u.RootID, "made after reconnecting")
	waitHead(t, heads, 3)
}

// Rate limits are shared: spreading attempts over instances doesn't buy
// more of them.
func TestRateLimitsAcrossInstances(t *testing.T) {
	t.Parallel()
	nodes := testutil.NewCluster(t, 2, func(d *router.Deps) {
		d.AuthRateLimitBurst, d.AuthRateLimitPerMinute = 3, 1
	})
	login := testutil.Request{Method: "POST", Path: "/auth/login",
		Body: map[string]string{"email": "nobody@example.com", "password": "whatever"}}
	nodes[0].API.Do(login).Expect(t, 401, "unauthorized")
	nodes[1].API.Do(login).Expect(t, 401, "unauthorized")
	nodes[0].API.Do(login).Expect(t, 401, "unauthorized")
	for _, n := range nodes {
		resp := n.API.Do(login)
		resp.Expect(t, 429, "rate_limited")
		if resp.Header.Get("Retry-After") == "" {
			t.Error("missing Retry-After")
		}
	}
}
