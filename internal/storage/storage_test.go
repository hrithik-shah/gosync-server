package storage_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/google/uuid"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"

	"gosync/internal/storage"
)

// backends returns every backend to run the suite against: local disk,
// an in-process fake S3, and a real S3 service when GOSYNC_TEST_S3_ENDPOINT
// (with _BUCKET, _ACCESS_KEY_ID and _SECRET_ACCESS_KEY) is set.
func backends(t *testing.T) map[string]storage.Storage {
	t.Helper()
	local, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	mem := s3mem.New()
	if err := mem.CreateBucket("test"); err != nil {
		t.Fatal(err)
	}
	fake := httptest.NewServer(gofakes3.New(mem).Server())
	t.Cleanup(fake.Close)
	fakeS3, err := storage.NewS3(storage.S3Config{
		Endpoint: fake.URL, Region: "us-east-1", Bucket: "test",
		AccessKeyID: "test", SecretAccessKey: "test", Prefix: "gosync",
	})
	if err != nil {
		t.Fatal(err)
	}

	other, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pool, err := storage.NewPool([]storage.Member{{Name: "first", Store: fakeS3, Writable: true}, {Name: "second", Store: other, Writable: true}})
	if err != nil {
		t.Fatal(err)
	}

	all := map[string]storage.Storage{"local": local, "fake s3": fakeS3, "pool": pool}
	if ep := os.Getenv("GOSYNC_TEST_S3_ENDPOINT"); ep != "" {
		real, err := storage.NewS3(storage.S3Config{
			Endpoint: ep, Region: envOr("GOSYNC_TEST_S3_REGION", "garage"), Bucket: os.Getenv("GOSYNC_TEST_S3_BUCKET"),
			AccessKeyID: os.Getenv("GOSYNC_TEST_S3_ACCESS_KEY_ID"), SecretAccessKey: os.Getenv("GOSYNC_TEST_S3_SECRET_ACCESS_KEY"),
			Prefix: "test-" + uuid.NewString(),
		})
		if err != nil {
			t.Fatal(err)
		}
		all["real s3"] = real
	}
	return all
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func read(t *testing.T, s storage.Storage, key string, offset, length int64) []byte {
	t.Helper()
	rc, err := s.Open(context.Background(), key, offset, length)
	if err != nil {
		t.Fatalf("Open(%s, %d, %d): %v", key, offset, length, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("reading %s: %v", key, err)
	}
	return data
}

func TestConformance(t *testing.T) {
	for name, s := range backends(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if err := s.Ping(ctx); err != nil {
				t.Fatalf("Ping: %v", err)
			}

			data := []byte("hello, content-addressed world")
			key := "sha256/ab/" + strings.Repeat("ab", 32) + "/" + uuid.NewString()
			if err := s.Put(ctx, key, bytes.NewReader(data), int64(len(data))); err != nil {
				t.Fatalf("Put: %v", err)
			}

			for _, tc := range []struct {
				offset, length int64
				want           string
			}{
				{0, -1, string(data)},
				{7, -1, string(data[7:])},
				{0, 5, "hello"},
				{7, 7, "content"},
				{3, 0, ""},
				{int64(len(data)) - 5, 5, "world"},
			} {
				if got := read(t, s, key, tc.offset, tc.length); string(got) != tc.want {
					t.Errorf("Open(%d, %d) = %q, want %q", tc.offset, tc.length, got, tc.want)
				}
			}

			t.Run("missing object", func(t *testing.T) {
				for _, length := range []int64{-1, 0, 3} {
					if _, err := s.Open(ctx, "nope/"+uuid.NewString(), 0, length); !errors.Is(err, storage.ErrNotFound) {
						t.Errorf("Open(missing, length %d) error = %v, want ErrNotFound", length, err)
					}
				}
				if err := s.Delete(ctx, "nope/"+uuid.NewString()); err != nil {
					t.Errorf("Delete(missing) = %v, want nil", err)
				}
			})

			t.Run("empty object", func(t *testing.T) {
				k := "empty/" + uuid.NewString()
				if err := s.Put(ctx, k, bytes.NewReader(nil), 0); err != nil {
					t.Fatalf("Put: %v", err)
				}
				if got := read(t, s, k, 0, -1); len(got) != 0 {
					t.Errorf("read %d bytes, want 0", len(got))
				}
			})

			t.Run("short body stores nothing", func(t *testing.T) {
				k := "short/" + uuid.NewString()
				err := s.Put(ctx, k, iotest.ErrReader(io.ErrUnexpectedEOF), 10)
				if err == nil {
					err = s.Put(ctx, k, strings.NewReader("abc"), 10)
				}
				if err == nil {
					t.Fatal("Put accepted a body shorter than its size")
				}
				if _, err := s.Open(ctx, k, 0, -1); !errors.Is(err, storage.ErrNotFound) {
					t.Errorf("after a failed Put, Open error = %v, want ErrNotFound", err)
				}
			})

			t.Run("large object, multipart", func(t *testing.T) {
				if testing.Short() {
					t.Skip("short mode")
				}
				big := make([]byte, 20<<20+123) // more than one 16 MiB part
				_, _ = rand.Read(big)
				k := "big/" + uuid.NewString()
				if err := s.Put(ctx, k, bytes.NewReader(big), int64(len(big))); err != nil {
					t.Fatalf("Put: %v", err)
				}
				if got := read(t, s, k, 0, -1); !bytes.Equal(got, big) {
					t.Fatal("large object read back differently")
				}
				if got := read(t, s, k, 17<<20, 10); !bytes.Equal(got, big[17<<20:17<<20+10]) {
					t.Error("range in the second part read back differently")
				}
			})

			if err := s.Delete(ctx, key); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			if _, err := s.Open(ctx, key, 0, -1); !errors.Is(err, storage.ErrNotFound) {
				t.Errorf("after Delete, Open error = %v, want ErrNotFound", err)
			}
		})
	}
}

func TestKeysCannotEscape(t *testing.T) {
	for name, s := range backends(t) {
		for _, key := range []string{"", "/abs", "a/../b", "..", "a//b", "a/./b", "sp ace", "back\\slash"} {
			if err := s.Put(context.Background(), key, strings.NewReader("x"), 1); err == nil {
				t.Errorf("%s: Put accepted key %q", name, key)
			}
		}
	}
}
