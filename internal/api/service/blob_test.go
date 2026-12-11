package service_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/service"
	"gosync/internal/storage"
	"gosync/internal/testutil"
)

// Uploads, version creation and the most aggressive garbage collection
// (no grace period) all at once. Versions may need retries, since their
// content can be collected before they are created; but no version may
// ever end up without content, and usage accounting must stay exact.
func TestGarbageCollectionRaces(t *testing.T) {
	t.Parallel()
	tr := newTree(t)
	dir := t.TempDir()
	store, err := storage.NewLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	blobs := service.NewBlobService(tr.s.db, store, 1<<20, 0)
	ctx := context.Background()

	stop := make(chan struct{})
	var gcRuns int
	var gcWG sync.WaitGroup
	gcWG.Add(1)
	go func() {
		defer gcWG.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, _, err := blobs.CollectGarbage(ctx, -time.Hour); err != nil {
				t.Errorf("CollectGarbage: %v", err)
				return
			}
			gcRuns++
		}
	}()

	const workers, files = 6, 8
	var retries sync.Map
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range files {
				content := fmt.Sprint("shared ", i%3) // the same content from several workers
				if i%2 == 0 {
					content = fmt.Sprint("own ", w, i)
				}
				sum := sha256.Sum256([]byte(content))
				hash := hex.EncodeToString(sum[:])
				for attempt := 0; ; attempt++ {
					if attempt == 50 {
						t.Errorf("worker %d file %d: still failing after 50 attempts", w, i)
						return
					}
					if _, _, err := blobs.Upload(ctx, tr.library, hash, int64(len(content)), strings.NewReader(content)); err != nil {
						t.Errorf("upload: %v", err)
						return
					}
					_, _, err := tr.files.Create(ctx, tr.library, tr.device, dto.CreateFileInput{
						ID: uuid.New(), ParentID: tr.root, Name: fmt.Sprint(w, "-", i),
						Version: dto.NewVersionInput{ID: uuid.New(), Size: int64(len(content)), ContentHash: hash, Mtime: time.Now()},
					})
					var ae *apperror.AppError
					if errors.As(err, &ae) && ae.Code == apperror.CodeContentMissing {
						retries.Store(fmt.Sprint(w, i), true) // collected in between: upload again
						continue
					}
					if err != nil {
						t.Errorf("create: %v", err)
						return
					}
					break
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	gcWG.Wait()

	testutil.CheckInvariants(t, tr.s.db, tr.library)

	// Every version's content is stored and reads back intact.
	var versions []struct {
		FileID uuid.UUID
		ID     uuid.UUID
		Hash   string `gorm:"column:content_hash"`
	}
	if err := tr.s.db.Raw(`SELECT file_id, id, content_hash FROM file_versions`).Scan(&versions).Error; err != nil {
		t.Fatal(err)
	}
	if len(versions) != workers*files {
		t.Fatalf("%d versions, want %d", len(versions), workers*files)
	}
	for _, v := range versions {
		c, err := blobs.VersionContent(ctx, tr.library, v.FileID, v.ID)
		if err != nil {
			t.Fatalf("version %s: %v", v.ID, err)
		}
		data, err := io.ReadAll(blobs.Reader(ctx, c))
		sum := sha256.Sum256(data)
		if err != nil || hex.EncodeToString(sum[:]) != v.Hash {
			t.Errorf("version %s: content unreadable or wrong: %v", v.ID, err)
		}
	}

	// Once everything settles, a last collection leaves exactly the
	// content the versions use, with no stray objects.
	if _, _, err := blobs.CollectGarbage(ctx, -time.Hour); err != nil {
		t.Fatal(err)
	}
	var rows int64
	tr.s.db.Raw(`SELECT count(*) FROM blobs`).Scan(&rows)
	objects := 0
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, _ error) error {
		if d != nil && d.Type().IsRegular() {
			objects++
		}
		return nil
	})
	if distinct := 3 + workers*files/2; rows != int64(distinct) || objects != distinct {
		t.Errorf("%d stored rows and %d objects, want %d of each", rows, objects, distinct)
	}
	n := 0
	retries.Range(func(any, any) bool { n++; return true })
	t.Logf("%d GC runs; %d files needed a retry", gcRuns, n)
}
