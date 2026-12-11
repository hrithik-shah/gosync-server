package service_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/service"
	"gosync/internal/models"
	"gosync/internal/storage"
	"gosync/internal/testutil"
)

// tree bundles the Phase 1 services on one library.
type tree struct {
	t       *testing.T
	s       services
	dirs    *service.DirectoryService
	files   *service.FileService
	sync    *service.SyncService
	blobs   *service.BlobService
	library uuid.UUID
	root    uuid.UUID
	device  uuid.UUID
}

func newTree(t *testing.T) *tree {
	t.Helper()
	s := newServices(t)
	reg := s.register(t, "tree@example.com")
	broker := service.NewBroker()
	t.Cleanup(broker.Close)
	tr := &tree{
		t: t, s: s,
		dirs:    service.NewDirectoryService(s.db, broker),
		files:   service.NewFileService(s.db, broker),
		sync:    service.NewSyncService(s.db, broker),
		blobs:   service.NewBlobService(s.db, mustLocal(t), 64<<20, 0),
		library: reg.DefaultLibraryID,
		device:  uuid.New(),
	}
	if _, _, err := s.devices.Create(context.Background(), reg.UserID, dto.CreateDeviceInput{ID: tr.device, Name: "d"}); err != nil {
		t.Fatal(err)
	}
	lib, err := s.libraries.Get(context.Background(), reg.UserID, reg.DefaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	tr.root = lib.RootDirectoryID
	return tr
}

// version uploads content to the library and returns a new version of
// it. Safe from goroutines: failures are reported with Errorf.
func (tr *tree) version(content string) dto.NewVersionInput {
	h := sha256.Sum256([]byte(content))
	hash := hex.EncodeToString(h[:])
	if _, _, err := tr.blobs.Upload(context.Background(), tr.library, hash, int64(len(content)), strings.NewReader(content)); err != nil {
		tr.t.Errorf("uploading content: %v", err)
	}
	return dto.NewVersionInput{ID: uuid.New(), Size: int64(len(content)), ContentHash: hash, Mtime: time.Now()}
}

// clientError reports whether err is a 4xx the API would return for a
// request that conflicts with the current state: expected in random
// operation sequences. Anything else is a server bug.
func clientError(err error) bool {
	var ae *apperror.AppError
	return errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500
}

// Random operations, with the invariants checked after every one: the
// incremental Merkle hashes always equal a full recompute, heads are the
// DAG's sinks, and seqs have no gaps.
func TestRandomOperationsKeepInvariants(t *testing.T) {
	t.Parallel()
	for seed := uint64(1); seed <= 4; seed++ {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			tr := newTree(t)
			rng := rand.New(rand.NewPCG(seed, seed))
			names := []string{"a", "b", "c", "Ä", "日本"}
			ctx := context.Background()

			var dirIDs, fileIDs []uuid.UUID
			dirIDs = append(dirIDs, tr.root)
			pick := func(ids []uuid.UUID) uuid.UUID { return ids[rng.IntN(len(ids))] }
			name := func() string { return names[rng.IntN(len(names))] }

			ops := map[string]int{}
			for step := 0; step < 150; step++ {
				var op string
				var err error
				switch r := rng.IntN(100); {
				case r < 15:
					op = "mkdir"
					id := uuid.New()
					_, _, err = tr.dirs.Create(ctx, tr.library, tr.device, dto.CreateDirectoryInput{ID: id, ParentID: pick(dirIDs), Name: name()})
					if err == nil {
						dirIDs = append(dirIDs, id)
					}
				case r < 30:
					op = "create file"
					id := uuid.New()
					_, _, err = tr.files.Create(ctx, tr.library, tr.device, dto.CreateFileInput{ID: id, ParentID: pick(dirIDs), Name: name() + ".txt", Version: tr.version(fmt.Sprint(step))})
					if err == nil {
						fileIDs = append(fileIDs, id)
					}
				case r < 50 && len(fileIDs) > 0:
					op = "version"
					f := pick(fileIDs)
					var page dto.VersionPage
					page, err = tr.files.ListVersions(ctx, tr.library, f, "", 500)
					if err == nil {
						// Any subset of the DAG as parents: forks, merges, stale bases.
						var parents []uuid.UUID
						for _, v := range page.Versions {
							if rng.IntN(3) == 0 {
								parents = append(parents, v.ID)
							}
						}
						if len(parents) == 0 {
							parents = []uuid.UUID{page.Versions[rng.IntN(len(page.Versions))].ID}
						}
						_, _, err = tr.files.CreateVersion(ctx, tr.library, tr.device, f, dto.CreateVersionInput{NewVersionInput: tr.version(fmt.Sprint(step)), ParentVersionIDs: parents})
					}
				case r < 60:
					op = "rename"
					n := name()
					if rng.IntN(2) == 0 && len(fileIDs) > 0 {
						n += ".txt"
						_, err = tr.files.Update(ctx, tr.library, tr.device, pick(fileIDs), dto.UpdateItemInput{Name: &n})
					} else {
						_, err = tr.dirs.Update(ctx, tr.library, tr.device, pick(dirIDs), dto.UpdateItemInput{Name: &n})
					}
				case r < 72:
					op = "move"
					p := pick(dirIDs)
					if rng.IntN(2) == 0 && len(fileIDs) > 0 {
						_, err = tr.files.Update(ctx, tr.library, tr.device, pick(fileIDs), dto.UpdateItemInput{ParentID: &p})
					} else {
						_, err = tr.dirs.Update(ctx, tr.library, tr.device, pick(dirIDs), dto.UpdateItemInput{ParentID: &p})
					}
				case r < 84:
					op = "delete"
					if rng.IntN(2) == 0 && len(fileIDs) > 0 {
						_, err = tr.files.Delete(ctx, tr.library, tr.device, pick(fileIDs), nil)
					} else {
						_, err = tr.dirs.Delete(ctx, tr.library, tr.device, pick(dirIDs), nil)
					}
				default:
					op = "restore"
					in := dto.RestoreInput{}
					if rng.IntN(2) == 0 {
						p := pick(dirIDs)
						in.ParentID = &p
					}
					if rng.IntN(2) == 0 {
						n := name() + "-restored"
						in.Name = &n
					}
					if rng.IntN(2) == 0 && len(fileIDs) > 0 {
						_, err = tr.files.Restore(ctx, tr.library, tr.device, pick(fileIDs), in)
					} else {
						_, err = tr.dirs.Restore(ctx, tr.library, tr.device, pick(dirIDs), in)
					}
				}
				if op == "" {
					continue
				}
				if err != nil && !clientError(err) {
					t.Fatalf("step %d (%s): %v", step, op, err)
				}
				if err == nil {
					ops[op]++
				}
				testutil.CheckInvariants(t, tr.s.db, tr.library)
				if t.Failed() {
					t.Fatalf("invariant broken after step %d (%s)", step, op)
				}
			}
			// Make sure the mix exercised every kind of operation.
			for _, op := range []string{"mkdir", "create file", "version", "rename", "move", "delete", "restore"} {
				if ops[op] == 0 {
					t.Errorf("no successful %q in this run; ops = %v", op, ops)
				}
			}
		})
	}
}

// Concurrent edits of one file from the same base: every upload wins
// (as a fork), seqs stay gap-free and every edit is in the event log.
func TestConcurrentVersions(t *testing.T) {
	t.Parallel()
	tr := newTree(t)
	ctx := context.Background()

	f := uuid.New()
	created, _, err := tr.files.Create(ctx, tr.library, tr.device, dto.CreateFileInput{ID: f, ParentID: tr.root, Name: "shared.txt", Version: tr.version("base")})
	if err != nil {
		t.Fatal(err)
	}
	base := created.File.Heads[0].ID

	const n = 12
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, err := tr.files.CreateVersion(ctx, tr.library, tr.device, f,
				dto.CreateVersionInput{NewVersionInput: tr.version(fmt.Sprint("edit ", i)), ParentVersionIDs: []uuid.UUID{base}})
			if err != nil {
				t.Errorf("edit %d: %v", i, err)
			}
		}()
	}
	close(start)
	wg.Wait()

	got, err := tr.files.Get(ctx, tr.library, f)
	if err != nil {
		t.Fatal(err)
	}
	// The first edit fast-forwards from base; each later one forks from it.
	if len(got.Heads) != n || !got.Conflict {
		t.Errorf("%d heads, want %d", len(got.Heads), n)
	}
	var events int64
	tr.s.db.Model(&models.Event{}).Where("library_id = ? AND type = 'version_created'", tr.library).Count(&events)
	if events != n {
		t.Errorf("%d version_created events, want %d", events, n)
	}
	testutil.CheckInvariants(t, tr.s.db, tr.library)
}

// Concurrent structural writes across the tree: no deadlocks, no lost
// events, consistent hashes.
func TestConcurrentStructureChanges(t *testing.T) {
	t.Parallel()
	tr := newTree(t)
	ctx := context.Background()

	const workers, each = 8, 10
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dir := uuid.New()
			if _, _, err := tr.dirs.Create(ctx, tr.library, tr.device, dto.CreateDirectoryInput{ID: dir, ParentID: tr.root, Name: fmt.Sprint("w", w)}); err != nil {
				t.Errorf("mkdir: %v", err)
				return
			}
			for i := range each {
				if _, _, err := tr.files.Create(ctx, tr.library, tr.device, dto.CreateFileInput{ID: uuid.New(), ParentID: dir, Name: fmt.Sprint(i), Version: tr.version(fmt.Sprint(w, i))}); err != nil {
					t.Errorf("create: %v", err)
				}
			}
		}()
	}
	wg.Wait()

	head, err := tr.sync.HeadSeq(ctx, tr.library)
	if err != nil {
		t.Fatal(err)
	}
	if head != workers*(each+1) {
		t.Errorf("head_seq = %d, want %d", head, workers*(each+1))
	}
	testutil.CheckInvariants(t, tr.s.db, tr.library)
}

func TestNameValidation(t *testing.T) {
	t.Parallel()
	tr := newTree(t)
	for name, want := range map[string]bool{
		"ok.txt": true, "日本語": true, "é": true, // NFC é
		"": false, "a/b": false, ".": false, "..": false, "é": false, "bad\xff": false,
	} {
		_, _, err := tr.dirs.Create(context.Background(), tr.library, tr.device, dto.CreateDirectoryInput{ID: uuid.New(), ParentID: tr.root, Name: name})
		if (err == nil) != want {
			t.Errorf("name %q: err = %v, want ok=%v", name, err, want)
		}
		var ae *apperror.AppError
		if err != nil && (!errors.As(err, &ae) || ae.Status != http.StatusBadRequest || ae.Code != apperror.CodeInvalidName) {
			t.Errorf("name %q: err = %v, want invalid_name", name, err)
		}
	}
}

// A child restored elsewhere while its deleted parent stays deleted must
// not come back inside the parent when the parent is restored later, and
// the parent's hash must no longer include it.
func TestRestoreAfterPartialRestore(t *testing.T) {
	t.Parallel()
	tr := newTree(t)
	ctx := context.Background()
	mkdir := func(parent uuid.UUID, name string) uuid.UUID {
		id := uuid.New()
		if _, _, err := tr.dirs.Create(ctx, tr.library, tr.device, dto.CreateDirectoryInput{ID: id, ParentID: parent, Name: name}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	a := mkdir(tr.root, "a")
	b := mkdir(a, "b")
	if _, _, err := tr.files.Create(ctx, tr.library, tr.device, dto.CreateFileInput{ID: uuid.New(), ParentID: b, Name: "f", Version: tr.version("f")}); err != nil {
		t.Fatal(err)
	}
	mkdir(a, "sibling")

	if _, err := tr.dirs.Delete(ctx, tr.library, tr.device, a, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.dirs.Restore(ctx, tr.library, tr.device, b, dto.RestoreInput{ParentID: &tr.root}); err != nil {
		t.Fatal(err)
	}
	if got, _ := tr.dirs.Get(ctx, tr.library, a); got.DeletedAt == nil {
		t.Fatal("restoring the child restored its parent too")
	}
	testutil.CheckInvariants(t, tr.s.db, tr.library)

	restored, err := tr.dirs.Restore(ctx, tr.library, tr.device, a, dto.RestoreInput{})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := tr.dirs.Get(ctx, tr.library, b); *got.ParentID != tr.root {
		t.Errorf("b moved back under a after a's restore")
	}
	page, err := tr.dirs.ListChildren(ctx, tr.library, restored.Directory.ID, "", 10, false)
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Directory.Name != "sibling" {
		t.Errorf("a's children after restore = %+v, %v", page.Entries, err)
	}
	testutil.CheckInvariants(t, tr.s.db, tr.library)
}

func mustLocal(t *testing.T) storage.Storage {
	t.Helper()
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return st
}
