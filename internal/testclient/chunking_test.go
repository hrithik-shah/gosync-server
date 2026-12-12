package testclient_test

import (
	"bytes"
	"context"
	"math/rand/v2"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"gosync/internal/chunker"
	"gosync/internal/testclient"
	"gosync/internal/testutil"
)

func random(seed byte, n int) []byte {
	b := make([]byte, n)
	_, _ = rand.NewChaCha8([32]byte{seed}).Read(b)
	return b
}

// TestSmallEditsMoveLittle is Phase 4's goal: a one-byte edit to a big
// file uploads, and downloads, about one chunk.
func TestSmallEditsMoveLittle(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := context.Background()
	a, b := w.client("a"), w.client("b")

	data := random(1, 12<<20)
	id := mustID(t)(a.CreateFile(ctx, a.RootID, "video.bin", string(data)))
	if got := a.Uploaded.Load(); got != int64(len(data)) {
		t.Fatalf("first upload sent %d bytes, want %d", got, len(data))
	}
	w.converged(a, b)
	if got := b.Downloaded.Load(); got != int64(len(data)) {
		t.Fatalf("first download fetched %d bytes, want %d", got, len(data))
	}

	edited := bytes.Clone(data)
	edited[7<<20] ^= 1
	sentBefore, fetchedBefore := a.Uploaded.Load(), b.Downloaded.Load()
	if err := a.Edit(ctx, id, string(edited)); err != nil {
		t.Fatal(err)
	}
	w.converged(a, b)
	sent, fetched := a.Uploaded.Load()-sentBefore, b.Downloaded.Load()-fetchedBefore
	t.Logf("one-byte edit to %d MiB: uploaded %d bytes, downloaded %d bytes", len(data)>>20, sent, fetched)
	if sent == 0 || sent > chunker.MaxSize || fetched == 0 || fetched > chunker.MaxSize {
		t.Fatalf("one-byte edit uploaded %d and downloaded %d bytes, want one chunk each", sent, fetched)
	}
	got, err := b.Download(ctx, id, b.Heads(id)[0])
	if err != nil || !bytes.Equal(got, edited) {
		t.Fatalf("b has the wrong content (err %v)", err)
	}
}

// TestSquashingKeepsHistoryShort edits a file many times in quick
// succession: the history keeps one version, and every client agrees.
func TestSquashingKeepsHistoryShort(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := context.Background()
	a, b := w.client("a"), w.client("b")
	id := mustID(t)(a.CreateFile(ctx, a.RootID, "notes.md", "draft 0"))
	w.converged(a, b)
	for i := 1; i <= 10; i++ {
		if err := a.Edit(ctx, id, "draft "+string(rune('0'+i%10))+" with more text"); err != nil {
			t.Fatal(err)
		}
	}
	w.converged(a, b)
	var page struct {
		Versions []struct{ ID uuid.UUID } `json:"versions"`
	}
	w.srv.API.Do(testutil.Request{Method: "GET", Path: "/libraries/" + w.u.LibraryID + "/files/" + id.String() + "/versions", Token: w.u.Access}).
		Want(t, 200).JSON(t, &page)
	if len(page.Versions) != 1 {
		t.Fatalf("history has %d versions after 11 quick saves, want 1", len(page.Versions))
	}

	// With squashing off, every save stays.
	a.SquashWindow = 0
	for i := range 3 {
		if err := a.Edit(ctx, id, "kept "+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	w.converged(a, b)
	w.srv.API.Do(testutil.Request{Method: "GET", Path: "/libraries/" + w.u.LibraryID + "/files/" + id.String() + "/versions", Token: w.u.Access}).
		Want(t, 200).JSON(t, &page)
	if len(page.Versions) != 4 {
		t.Fatalf("history has %d versions, want 4", len(page.Versions))
	}
}

// TestOfflineEditOfSquashedVersion: b edits a version that a squashes
// before b syncs. That must still be a conflict, and everyone converges.
func TestOfflineEditOfSquashedVersion(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := context.Background()
	a, b := w.client("a"), w.client("b")
	id := mustID(t)(a.CreateFile(ctx, a.RootID, "doc.txt", "one"))
	w.converged(a, b)
	if err := a.Edit(ctx, id, "two"); err != nil { // squashes "one"
		t.Fatal(err)
	}
	if err := b.Edit(ctx, id, "offline edit of one"); err != nil {
		t.Fatal(err)
	}
	w.converged(a, b)
	if heads := a.Heads(id); len(heads) != 2 {
		t.Fatalf("file has %d heads, want a conflict of 2", len(heads))
	}
	// Editing the conflicted file merges it: a merge is never squashed.
	if err := a.Edit(ctx, id, "merged"); err != nil {
		t.Fatal(err)
	}
	w.converged(a, b)
	if heads := b.Heads(id); len(heads) != 1 {
		t.Fatalf("file has %d heads after the merge", len(heads))
	}
}

// TestWholeFileClients mixes a client that uploads whole files (as in
// Phase 2) with chunking clients: content is the same either way.
func TestWholeFileClients(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := context.Background()
	old, cur := w.client("old"), w.client("new")
	old.WholeFiles = true
	data := string(random(2, 3<<20))
	id := mustID(t)(old.CreateFile(ctx, old.RootID, "photo.raw", data))
	w.converged(old, cur)
	got, err := cur.Download(ctx, id, cur.Heads(id)[0])
	if err != nil || string(got) != data {
		t.Fatalf("chunking client can't read a whole-file version (err %v)", err)
	}
	if err := cur.Edit(ctx, id, data+"more"); err != nil {
		t.Fatal(err)
	}
	w.converged(old, cur)
}

// TestVersionRateRetries: a client that saves faster than the server
// allows waits and retries instead of failing.
func TestVersionRateRetries(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	const minInterval = 600 * time.Millisecond
	srv.Files.SetVersionRules(minInterval, time.Hour)
	u := srv.SignUp(t, "rate@example.com")
	c := testclient.New(srv.URL, u.Access, uuid.MustParse(u.LibraryID), uuid.MustParse(u.RootID), uuid.MustParse(srv.AddDevice(t, u, "fast")))
	ctx := context.Background()
	id := mustID(t)(c.CreateFile(ctx, c.RootID, "log.txt", "0"))
	start := time.Now()
	for i := 1; i <= 2; i++ {
		if err := c.Edit(ctx, id, "line "+string(rune('0'+i))); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took < minInterval {
		t.Errorf("two edits took %v, under the %v the server requires between versions", took, minInterval)
	}
}

// latency delays every request, standing in for a slow link.
type latency struct {
	rt    http.RoundTripper
	delay time.Duration
}

func (l latency) RoundTrip(r *http.Request) (*http.Response, error) {
	time.Sleep(l.delay)
	return l.rt.RoundTrip(r)
}

// BenchmarkOneByteEdit compares bytes uploaded for a one-byte edit of a
// 100 MiB file uploaded whole (Phase 2) and in chunks (Phase 4).
//
//	go test ./internal/testclient -run x -bench OneByteEdit -benchtime 1x
func BenchmarkOneByteEdit(b *testing.B) {
	data := random(9, 100<<20)
	edited := bytes.Clone(data)
	edited[len(edited)/2] ^= 1
	for _, whole := range []bool{true, false} {
		name := map[bool]string{true: "whole-file", false: "chunked"}[whole]
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				b.StopTimer()
				srv := testutil.NewServerWithReadTimeout(b, 0, testutil.WithLimits(1<<30, 0))
				u := srv.SignUp(b, "bench@example.com")
				c := testclient.New(srv.URL, u.Access, uuid.MustParse(u.LibraryID), uuid.MustParse(u.RootID), uuid.MustParse(srv.AddDevice(b, u, "bench")))
				c.WholeFiles = whole
				c.HTTP.Timeout = 5 * time.Minute
				ctx := context.Background()
				id, err := c.CreateFile(ctx, c.RootID, "big.bin", string(data))
				if err != nil {
					b.Fatal(err)
				}
				before := c.Uploaded.Load()
				b.StartTimer()
				if err := c.Edit(ctx, id, string(edited)); err != nil {
					b.Fatal(err)
				}
				b.ReportMetric(float64(c.Uploaded.Load()-before), "bytes-uploaded")
			}
		})
	}
}

// BenchmarkParallelUpload uploads 128 MiB over a link with 20 ms of
// latency per request, one chunk at a time and eight at a time.
//
//	go test ./internal/testclient -run x -bench ParallelUpload -benchtime 1x
func BenchmarkParallelUpload(b *testing.B) {
	data := string(random(8, 128<<20))
	for _, parallel := range []int{1, 8} {
		b.Run("parallel="+string(rune('0'+parallel)), func(b *testing.B) {
			for b.Loop() {
				b.StopTimer()
				srv := testutil.NewServerWithReadTimeout(b, 0, testutil.WithLimits(1<<30, 0))
				u := srv.SignUp(b, "bench@example.com")
				c := testclient.New(srv.URL, u.Access, uuid.MustParse(u.LibraryID), uuid.MustParse(u.RootID), uuid.MustParse(srv.AddDevice(b, u, "bench")))
				c.Parallel = parallel
				c.HTTP = &http.Client{Timeout: 5 * time.Minute, Transport: latency{rt: http.DefaultTransport, delay: 20 * time.Millisecond}}
				b.StartTimer()
				if _, err := c.CreateFile(context.Background(), c.RootID, "big.bin", data); err != nil {
					b.Fatal(err)
				}
				b.SetBytes(int64(len(data)))
			}
		})
	}
}
