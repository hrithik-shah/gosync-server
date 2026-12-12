package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"gosync/internal/storage"
)

func locals(t *testing.T, names ...string) map[string]storage.Storage {
	t.Helper()
	out := map[string]storage.Storage{}
	for _, n := range names {
		s, err := storage.NewLocal(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		out[n] = s
	}
	return out
}

func hashOf(i int) string {
	sum := sha256.Sum256([]byte(fmt.Sprint(i)))
	return hex.EncodeToString(sum[:])
}

func TestPoolSpreadsAndFinds(t *testing.T) {
	ctx := context.Background()
	s := locals(t, "one", "two", "old")
	pool, err := storage.NewPool([]storage.Member{
		{Name: "one", Store: s["one"], Writable: true},
		{Name: "two", Store: s["two"], Writable: true},
		{Name: "old", Store: s["old"]}, // draining: read, never written
	})
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for i := range 400 {
		h := hashOf(i)
		key := pool.Place(h, "sha256/"+h[:2]+"/"+h+"/x")
		name := strings.Split(key, "/")[1]
		counts[name]++
		if err := pool.Put(ctx, key, strings.NewReader("data"), 4); err != nil {
			t.Fatal(err)
		}
		// The object is in the store its key names, under the inner key.
		r, err := s[name].Open(ctx, strings.SplitN(key, "/", 3)[2], 0, -1)
		if err != nil {
			t.Fatalf("object %s isn't in store %s: %v", key, name, err)
		}
		r.Close()
	}
	if counts["old"] != 0 || counts["one"] < 150 || counts["two"] < 150 {
		t.Fatalf("placement %v: want an even spread over the writable stores only", counts)
	}

	// Keys from before pooling live in the first store.
	if err := s["one"].Put(ctx, "sha256/legacy", strings.NewReader("legacy"), 6); err != nil {
		t.Fatal(err)
	}
	if got := read(t, pool, "sha256/legacy", 0, -1); string(got) != "legacy" {
		t.Fatalf("legacy key read %q", got)
	}
	if pool.LegacyPrefix()+"sha256/legacy" != "store/one/sha256/legacy" {
		t.Fatalf("legacy prefix %q", pool.LegacyPrefix())
	}
	if got := read(t, pool, "store/one/sha256/legacy", 0, -1); string(got) != "legacy" {
		t.Fatalf("adopted legacy key read %q", got)
	}

	// A draining store is still read from and deleted from.
	if err := s["old"].Put(ctx, "sha256/kept", strings.NewReader("kept"), 4); err != nil {
		t.Fatal(err)
	}
	if got := read(t, pool, "store/old/sha256/kept", 0, -1); string(got) != "kept" {
		t.Fatalf("draining store read %q", got)
	}
	if err := pool.Delete(ctx, "store/old/sha256/kept"); err != nil {
		t.Fatal(err)
	}
	if _, err := s["old"].Open(ctx, "sha256/kept", 0, -1); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("delete through the pool left the object: %v", err)
	}

	if _, err := pool.Open(ctx, "store/gone/sha256/x", 0, -1); err == nil {
		t.Fatal("a key naming an unconfigured store was accepted")
	}
}

// Adding a store moves only new placements onto it: anything placed
// elsewhere before stays where it was (rendezvous hashing).
func TestPoolGrowsWithoutMoving(t *testing.T) {
	s := locals(t, "one", "two", "three")
	two, _ := storage.NewPool([]storage.Member{{Name: "one", Store: s["one"], Writable: true}, {Name: "two", Store: s["two"], Writable: true}})
	three, _ := storage.NewPool([]storage.Member{{Name: "one", Store: s["one"], Writable: true}, {Name: "two", Store: s["two"], Writable: true}, {Name: "three", Store: s["three"], Writable: true}})
	moved, toC := 0, 0
	for i := range 600 {
		before, after := two.Place(hashOf(i), "k"), three.Place(hashOf(i), "k")
		if before != after {
			moved++
			if strings.HasPrefix(after, "store/three/") {
				toC++
			}
		}
	}
	if moved != toC || toC < 120 || toC > 280 {
		t.Fatalf("%d placements moved, %d of them to the new store: want about a third, all to it", moved, toC)
	}
}

func TestPoolConfig(t *testing.T) {
	s := locals(t, "one")
	for _, members := range [][]storage.Member{
		{{Name: "one", Store: s["one"]}}, // nothing writable
		{{Name: "one", Store: s["one"], Writable: true}, {Name: "one", Store: s["one"], Writable: true}}, // duplicate
		{{Name: "Bad_Name", Store: s["one"], Writable: true}},
	} {
		if _, err := storage.NewPool(members); err == nil {
			t.Errorf("NewPool(%v) accepted a bad pool", members)
		}
	}
	pool, _ := storage.NewPool([]storage.Member{{Name: "one", Store: s["one"], Writable: true}, {Name: "two", Store: failing{}, Writable: true}})
	if err := pool.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "store two") {
		t.Fatalf("Ping = %v, want store two's failure", err)
	}
}

type failing struct{}

func (failing) Put(context.Context, string, io.Reader, int64) error { return errors.New("down") }
func (failing) Open(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return nil, errors.New("down")
}
func (failing) Delete(context.Context, string) error { return errors.New("down") }
func (failing) Ping(context.Context) error           { return errors.New("down") }
