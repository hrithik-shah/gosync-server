package testclient_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/google/uuid"

	"gosync/internal/testclient"
	"gosync/internal/testutil"
)

type world struct {
	t   *testing.T
	srv *testutil.Server
	u   testutil.User
}

func newWorld(t *testing.T) *world {
	t.Helper()
	srv := testutil.NewServer(t)
	// Small K and tree pages, so modest trees take the Merkle and paging paths.
	srv.Sync.SetTuning(15, 2)
	return &world{t: t, srv: srv, u: srv.SignUp(t, "sync@example.com")}
}

func (w *world) client(name string) *testclient.Client {
	w.t.Helper()
	dev := w.srv.AddDevice(w.t, w.u, name)
	return testclient.New(w.srv.URL, w.u.Access, uuid.MustParse(w.u.LibraryID), uuid.MustParse(w.u.RootID), uuid.MustParse(dev))
}

func (w *world) serverRoot() string {
	w.t.Helper()
	var info struct {
		RootHash string `json:"root_hash"`
	}
	w.srv.API.Do(testutil.Request{Method: "GET", Path: "/libraries/" + w.u.LibraryID, Token: w.u.Access}).Want(w.t, 200).JSON(w.t, &info)
	return info.RootHash
}

// converged syncs every client and checks they all match the server.
func (w *world) converged(clients ...*testclient.Client) {
	w.t.Helper()
	ctx := context.Background()
	for _, c := range clients {
		if _, err := c.Sync(ctx); err != nil {
			w.t.Fatalf("sync: %v", err)
		}
	}
	want := w.serverRoot()
	for i, c := range clients {
		if got := c.RootHash().String(); got != want {
			w.t.Fatalf("client %d root %s, server %s\nclient %d tree:\n%s\nclient 0 tree:\n%s", i, got, want, i, c.Snapshot(), clients[0].Snapshot())
		}
		if mode, err := c.Sync(ctx); err != nil || mode != "up_to_date" {
			w.t.Fatalf("client %d: second sync mode %q, %v; want up_to_date", i, mode, err)
		}
		// Every head's content downloads intact.
		_, files := c.Items()
		for _, f := range files {
			for _, v := range c.Heads(f) {
				if _, err := c.Download(ctx, f, v); err != nil {
					w.t.Fatalf("client %d: %v", i, err)
				}
			}
		}
	}
	testutil.CheckInvariants(w.t, w.srv.DB, uuid.MustParse(w.u.LibraryID))
}

// mustID unwraps (id, err) results, failing the test on an error.
func mustID(t *testing.T) func(uuid.UUID, error) uuid.UUID {
	return func(id uuid.UUID, err error) uuid.UUID {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func ptr[T any](v T) *T { return &v }

func TestOfflineEditsConverge(t *testing.T) {
	t.Parallel()
	must := mustID(t)
	w := newWorld(t)
	ctx := context.Background()
	a, b := w.client("a"), w.client("b")
	root := uuid.MustParse(w.u.RootID)

	docs := must(a.Mkdir(ctx, root, "docs"))
	photos := must(a.Mkdir(ctx, root, "photos"))
	notes := must(a.CreateFile(ctx, docs, "notes.txt", "v1"))
	todo := must(a.CreateFile(ctx, root, "todo.txt", "buy milk"))
	w.converged(a, b)

	// Both edit offline.
	ok(t, a.Edit(ctx, notes, "a's edit"))
	ok(t, b.Edit(ctx, notes, "b's edit")) // same base: fork
	ok(t, a.Update(ctx, docs, ptr("Documents"), nil))
	ok(t, b.Update(ctx, todo, nil, &docs)) // into the folder a renamed
	ok(t, b.Delete(ctx, photos))
	_, err := a.CreateFile(ctx, photos, "cat.jpg", "meow") // b already deleted it
	if code := testclient.Code(err); code != "parent_deleted" {
		t.Fatalf("create in deleted folder: %v, want parent_deleted", err)
	}
	w.converged(a, b)

	if got, _ := a.Find("/Documents/todo.txt"); got != todo {
		t.Errorf("todo.txt not in renamed folder:\n%s", a.Snapshot())
	}
	if _, found := b.Find("/photos"); found {
		t.Error("deleted folder still on b")
	}
	if len(a.Heads(notes)) != 2 || len(b.Heads(notes)) != 2 {
		t.Fatalf("conflict not visible: a %v, b %v", a.Heads(notes), b.Heads(notes))
	}

	// b resolves the conflict; a sees one head again.
	ok(t, b.Edit(ctx, notes, "merged"))
	w.converged(a, b)
	if len(a.Heads(notes)) != 1 {
		t.Errorf("a still sees %d heads after merge", len(a.Heads(notes)))
	}
}

func TestStaleClientUsesMerkleWalk(t *testing.T) {
	t.Parallel()
	must := mustID(t)
	w := newWorld(t)
	ctx := context.Background()
	a, b := w.client("a"), w.client("b")
	root := uuid.MustParse(w.u.RootID)

	stay := must(a.Mkdir(ctx, root, "stays"))
	gone := must(a.Mkdir(ctx, root, "goes"))
	moved := must(a.CreateFile(ctx, gone, "keep.txt", "k"))
	must(a.CreateFile(ctx, gone, "lose.txt", "l"))
	w.converged(a, b)

	// While b is away: a reshapes the tree, and old events are pruned.
	ok(t, a.Update(ctx, moved, ptr("kept.txt"), &stay))
	ok(t, a.Delete(ctx, gone))
	deep := must(a.Mkdir(ctx, stay, "deep"))
	for i := range 30 {
		must(a.CreateFile(ctx, deep, fmt.Sprint(i), fmt.Sprint(i)))
	}
	if _, err := w.srv.Sync.PruneEvents(ctx, 5, -time.Hour); err != nil {
		t.Fatal(err)
	}

	mode, err := b.Sync(ctx)
	if err != nil || mode != "merkle" {
		t.Fatalf("stale client sync = %q, %v; want merkle", mode, err)
	}
	w.converged(a, b)
	if got, _ := b.Find("/stays/kept.txt"); got != moved {
		t.Errorf("moved file not found by its ID on b:\n%s", b.Snapshot())
	}

	// A brand-new device starts from scratch the same way.
	c := w.client("c")
	w.converged(a, b, c)
}

// Several clients make random changes, syncing now and then; some syncs
// happen after pruning. In the end every client matches the server.
func TestRandomClientsConverge(t *testing.T) {
	t.Parallel()
	for seed := uint64(1); seed <= 3; seed++ {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			ctx := context.Background()
			rng := rand.New(rand.NewPCG(seed, 99))
			clients := []*testclient.Client{w.client("a"), w.client("b"), w.client("c")}
			root := uuid.MustParse(w.u.RootID)
			names := []string{"a", "b", "c", "d"}

			pick := func(ids []uuid.UUID) (uuid.UUID, bool) {
				if len(ids) == 0 {
					return uuid.Nil, false
				}
				return ids[rng.IntN(len(ids))], true
			}
			anyDir := func(c *testclient.Client) uuid.UUID {
				dirs, _ := c.Items()
				if d, ok := pick(dirs); ok && rng.IntN(3) > 0 {
					return d
				}
				return root
			}

			writes, rejected := 0, 0
			modes := map[string]int{}
			for step := 0; step < 250; step++ {
				c := clients[rng.IntN(len(clients))]
				dirs, files := c.Items()
				var err error
				switch r := rng.IntN(100); {
				case r < 12:
					var mode string
					if mode, err = c.Sync(ctx); err != nil {
						t.Fatalf("step %d sync: %v", step, err)
					}
					modes[mode]++
					continue
				case r < 14:
					if _, err = w.srv.Sync.PruneEvents(ctx, int64(rng.IntN(20)+1), -time.Hour); err != nil {
						t.Fatal(err)
					}
					continue
				case r < 30:
					_, err = c.Mkdir(ctx, anyDir(c), names[rng.IntN(len(names))])
				case r < 48:
					_, err = c.CreateFile(ctx, anyDir(c), names[rng.IntN(len(names))]+".txt", fmt.Sprint(step))
				case r < 68:
					if f, ok := pick(files); ok {
						err = c.Edit(ctx, f, fmt.Sprint(step))
					}
				case r < 78:
					if id, ok := pick(append(dirs, files...)); ok {
						n := names[rng.IntN(len(names))] + "x"
						err = c.Update(ctx, id, &n, nil)
					}
				case r < 90:
					if id, ok := pick(append(dirs, files...)); ok {
						p := anyDir(c)
						err = c.Update(ctx, id, nil, &p)
					}
				default:
					if id, ok := pick(append(dirs, files...)); ok {
						err = c.Delete(ctx, id)
					}
				}
				switch {
				case err == nil:
					writes++
				case testclient.Code(err) != "":
					// The client acted on a stale view; a real client
					// would sync and retry. Server errors are bugs.
					var ae *testclient.APIError
					if asAPIError(err, &ae) && ae.Status >= 500 {
						t.Fatalf("step %d: %v", step, err)
					}
					rejected++
				default:
					t.Fatalf("step %d: %v", step, err)
				}
			}
			w.converged(clients...)
			if modes["events"] == 0 || modes["merkle"] == 0 {
				t.Errorf("sync modes used: %v; want both events and merkle", modes)
			}
			var squashed int64
			w.srv.DB.Raw(`SELECT count(*) FROM file_versions WHERE squashed_at IS NOT NULL`).Scan(&squashed)
			t.Logf("%d writes, %d rejected, %d versions squashed, syncs %v", writes, rejected, squashed, modes)
			if squashed == 0 {
				t.Error("no edit was squashed: the test isn't exercising squashing")
			}
			if writes < 100 {
				t.Errorf("only %d successful writes (%d rejected): the test isn't exercising much", writes, rejected)
			}
		})
	}
}

func asAPIError(err error, target **testclient.APIError) bool { return errors.As(err, target) }
