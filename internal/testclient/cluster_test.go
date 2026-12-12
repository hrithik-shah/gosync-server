package testclient_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"gosync/internal/testclient"
	"gosync/internal/testutil"
)

// TestParallelClientsAcrossInstances runs several clients at once, split
// over two server instances that share a database and storage, while
// both instances also prune events, collect garbage and check content in
// tight loops. Nothing is serialized by the test: every ordering the
// database allows can happen. In the end every client matches the server,
// the server's invariants hold, and no stored content went missing.
func TestParallelClientsAcrossInstances(t *testing.T) {
	t.Parallel()
	nodes := testutil.NewCluster(t, 2)
	for _, n := range nodes {
		n.Sync.SetTuning(15, 2) // small pages: Merkle walks and paging happen
	}
	u := nodes[0].SignUp(t, "cluster@example.com")
	lib, root := uuid.MustParse(u.LibraryID), uuid.MustParse(u.RootID)
	var clients []*testclient.Client
	for i := range 6 {
		n := nodes[i%2]
		c := testclient.New(n.URL, u.Access, lib, root, uuid.MustParse(n.AddDevice(t, u, fmt.Sprint("device-", i))))
		c.SquashWindow = 50 * time.Millisecond // some edits squash, most don't
		clients = append(clients, c)
	}

	ctx := context.Background()
	jobsCtx, stopJobs := context.WithCancel(ctx)
	var jobs sync.WaitGroup
	var pruned, collected atomic.Int64
	for _, n := range nodes {
		jobs.Add(1)
		go func() {
			defer jobs.Done()
			for jobsCtx.Err() == nil {
				if p, err := n.Sync.PruneEvents(jobsCtx, 5, -time.Hour); err == nil {
					pruned.Add(p)
				} else if jobsCtx.Err() == nil {
					t.Errorf("pruning: %v", err)
				}
				// A short grace period, so collection races with
				// uploads that versions haven't claimed yet.
				if u, c, err := n.Blobs.CollectGarbage(jobsCtx, 300*time.Millisecond); err == nil {
					collected.Add(u + c)
				} else if jobsCtx.Err() == nil {
					t.Errorf("collecting garbage: %v", err)
				}
				if _, failed, err := n.Blobs.VerifyContent(jobsCtx, 50, 0); err != nil && jobsCtx.Err() == nil {
					t.Errorf("checking content: %v", err)
				} else if failed > 0 {
					t.Errorf("content check found %d bad versions", failed)
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
	}

	var writes, rejected atomic.Int64
	g := new(errgroup.Group)
	for i, c := range clients {
		g.Go(func() error {
			rng := rand.New(rand.NewPCG(uint64(i), 7))
			names := []string{"a", "b", "c"}
			pick := func(ids []uuid.UUID) (uuid.UUID, bool) {
				if len(ids) == 0 {
					return uuid.Nil, false
				}
				return ids[rng.IntN(len(ids))], true
			}
			anyDir := func() uuid.UUID {
				dirs, _ := c.Items()
				if d, ok := pick(dirs); ok && rng.IntN(3) > 0 {
					return d
				}
				return root
			}
			content := func(step int) string {
				if rng.IntN(8) == 0 { // a few multi-chunk files
					b := make([]byte, 600<<10+rng.IntN(1<<20))
					_, _ = rand.NewChaCha8([32]byte{byte(i), byte(step)}).Read(b)
					return string(b)
				}
				return fmt.Sprint(i, "-", step)
			}
			for step := range 60 {
				dirs, files := c.Items()
				var err error
				switch r := rng.IntN(100); {
				case r < 15:
					if _, err := c.Sync(ctx); err != nil {
						return fmt.Errorf("client %d step %d sync: %w", i, step, err)
					}
					continue
				case r < 30:
					_, err = c.Mkdir(ctx, anyDir(), names[rng.IntN(len(names))])
				case r < 50:
					_, err = c.CreateFile(ctx, anyDir(), names[rng.IntN(len(names))]+".bin", content(step))
				case r < 75:
					if f, ok := pick(files); ok {
						err = c.Edit(ctx, f, content(step))
					}
				case r < 85:
					if id, ok := pick(append(dirs, files...)); ok {
						n := names[rng.IntN(len(names))] + "x"
						err = c.Update(ctx, id, &n, nil)
					}
				case r < 93:
					if id, ok := pick(append(dirs, files...)); ok {
						p := anyDir()
						err = c.Update(ctx, id, nil, &p)
					}
				default:
					if id, ok := pick(append(dirs, files...)); ok {
						err = c.Delete(ctx, id)
					}
				}
				switch {
				case err == nil:
					writes.Add(1)
				case testclient.Code(err) != "":
					var ae *testclient.APIError
					if asAPIError(err, &ae) && ae.Status >= 500 {
						return fmt.Errorf("client %d step %d: %w", i, step, err)
					}
					rejected.Add(1) // acted on a stale view, or lost a race
				default:
					return fmt.Errorf("client %d step %d: %w", i, step, err)
				}
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	stopJobs()
	jobs.Wait()

	// Every client converges on the server's tree, whichever instance it
	// talks to, and every head's content downloads intact.
	for _, c := range clients {
		if _, err := c.Sync(ctx); err != nil {
			t.Fatalf("final sync: %v", err)
		}
	}
	var info struct {
		RootHash string `json:"root_hash"`
	}
	nodes[1].API.Do(testutil.Request{Method: "GET", Path: "/libraries/" + u.LibraryID, Token: u.Access}).Want(t, 200).JSON(t, &info)
	for i, c := range clients {
		if got := c.RootHash().String(); got != info.RootHash {
			t.Fatalf("client %d root %s, server %s", i, got, info.RootHash)
		}
		_, files := c.Items()
		for _, f := range files {
			for _, v := range c.Heads(f) {
				if _, err := c.Download(ctx, f, v); err != nil {
					t.Fatalf("client %d: %v", i, err)
				}
			}
		}
	}
	testutil.CheckInvariants(t, nodes[0].DB, lib)

	// Every remaining version checks out.
	for {
		checked, failed, err := nodes[1].Blobs.VerifyContent(ctx, 100, 0)
		if err != nil || failed > 0 {
			t.Fatalf("content check: %d failed, %v", failed, err)
		}
		if checked == 0 {
			break
		}
	}
	var bad int64
	nodes[0].DB.Raw(`SELECT count(*) FROM file_versions WHERE squashed_at IS NULL AND (verified_at IS NULL OR content_ok IS NOT TRUE)`).Scan(&bad)
	if bad > 0 {
		t.Fatalf("%d versions unchecked or bad", bad)
	}
	t.Logf("%d writes, %d rejected; %d events pruned, %d uploads/copies collected", writes.Load(), rejected.Load(), pruned.Load(), collected.Load())
	if writes.Load() < 150 || pruned.Load() == 0 {
		t.Errorf("too little happened to mean much")
	}
}
