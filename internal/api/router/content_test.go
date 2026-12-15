package router_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"gosync/internal/api/dto"
	"gosync/internal/testutil"
)

// storedObjects counts content objects in the server's storage directory.
func storedObjects(t *testing.T, srv *testutil.Server) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(srv.StorageDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			n++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (l *lib) missing(hashes ...string) []string {
	l.t.Helper()
	var out struct{ Missing []string }
	l.do("POST", "/blobs/missing", map[string]any{"hashes": hashes}).Want(l.t, 200).JSON(l.t, &out)
	return out.Missing
}

func (l *lib) info() struct {
	BytesUsed  int64 `json:"bytes_used"`
	QuotaBytes int64 `json:"quota_bytes"`
} {
	l.t.Helper()
	var out struct {
		BytesUsed  int64 `json:"bytes_used"`
		QuotaBytes int64 `json:"quota_bytes"`
	}
	l.srv.API.Do(testutil.Request{Method: "GET", Path: "/libraries/" + l.u.LibraryID, Token: l.u.Access}).Want(l.t, 200).JSON(l.t, &out)
	return out
}

func TestUploads(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "uploads@example.com")
	content := "the quick brown fox"
	hash := contentHash(content)

	if got := l.missing(hash, contentHash("other")); len(got) != 2 || got[0] != hash {
		t.Fatalf("missing before upload = %v", got)
	}
	var blob dto.Blob
	l.do("PUT", "/blobs/"+hash, content, octetStream).Want(t, 201).JSON(t, &blob)
	if blob.Hash != hash || blob.Size != int64(len(content)) {
		t.Errorf("blob = %+v", blob)
	}
	if got := l.missing(hash, contentHash("other")); len(got) != 1 || got[0] != contentHash("other") {
		t.Errorf("missing after upload = %v", got)
	}
	if got := l.info().BytesUsed; got != int64(len(content)) {
		t.Errorf("bytes_used = %d, want %d", got, len(content))
	}

	t.Run("re-upload is skipped", func(t *testing.T) {
		// The body is wrong, which proves the server didn't read it.
		l.do("PUT", "/blobs/"+hash, strings.Repeat("x", len(content)), octetStream).Want(t, 200).JSON(t, &blob)
		if blob.Size != int64(len(content)) {
			t.Errorf("blob = %+v", blob)
		}
		if got := l.info().BytesUsed; got != int64(len(content)) {
			t.Errorf("bytes_used = %d after a repeat upload, want %d", got, len(content))
		}
	})

	t.Run("wrong bytes store nothing", func(t *testing.T) {
		before := storedObjects(t, srv)
		h := contentHash("expected")
		e := l.do("PUT", "/blobs/"+h, "something else", octetStream).Expect(t, 400, "content_mismatch")
		if e.Details["actual_hash"] != contentHash("something else") {
			t.Errorf("details = %v", e.Details)
		}
		if got := l.missing(h); len(got) != 1 {
			t.Error("mismatched upload was recorded")
		}
		if after := storedObjects(t, srv); after != before {
			t.Errorf("stored objects %d → %d after a rejected upload", before, after)
		}
	})

	t.Run("bad hash in path", func(t *testing.T) {
		l.do("PUT", "/blobs/"+strings.ToUpper(hash), content, octetStream, invalid).Expect(t, 400, "invalid_request")
	})

	t.Run("needs Content-Length", func(t *testing.T) {
		// A reader of unknown length makes the client send chunked.
		resp := srv.API.Raw("PUT", "/api/v1/libraries/"+l.u.LibraryID+"/blobs/"+contentHash("chunked"),
			io.MultiReader(strings.NewReader("chunked")), map[string]string{
				"Authorization": "Bearer " + l.u.Access, "Content-Type": "application/octet-stream"})
		resp.Expect(t, 411, "length_required")
	})

	t.Run("empty content", func(t *testing.T) {
		f := l.createFile(l.u.RootID, "empty.txt", "")
		body := l.do("GET", "/files/"+f.File.ID.String()+"/content", nil).Want(t, 200).Body
		if len(body) != 0 {
			t.Errorf("empty file downloaded %d bytes", len(body))
		}
	})

	t.Run("versions need their content", func(t *testing.T) {
		body := map[string]any{"id": uuid.NewString(), "parent_id": l.u.RootID, "name": "ghost.txt", "version": newVersionBodyNoUpload("never uploaded")}
		e := l.do("POST", "/files", body).Expect(t, 409, "content_missing")
		if m, _ := e.Details["missing"].([]any); len(m) != 1 || m[0] != contentHash("never uploaded") {
			t.Errorf("details = %v", e.Details)
		}
		wrongSize := newVersionBodyNoUpload(content)
		wrongSize["size"] = 3
		body = map[string]any{"id": uuid.NewString(), "parent_id": l.u.RootID, "name": "short.txt", "version": wrongSize}
		e = l.do("POST", "/files", body).Expect(t, 400, "invalid_request")
		if e.Details["field"] != "version.size" || e.Details["rule"] != "content_size" {
			t.Errorf("details = %v", e.Details)
		}
	})
}

func TestUploadLimits(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t, testutil.WithLimits(100, 30))
	l := newLib(t, srv, "limits@example.com")

	big := strings.Repeat("b", 101)
	e := l.do("PUT", "/blobs/"+contentHash(big), big, octetStream).Expect(t, 413, "payload_too_large")
	if e.Details["limit_bytes"] != float64(100) {
		t.Errorf("details = %v", e.Details)
	}

	a, b := strings.Repeat("a", 20), strings.Repeat("c", 20)
	l.upload(a)
	if i := l.info(); i.BytesUsed != 20 || i.QuotaBytes != 30 {
		t.Errorf("library usage = %+v", i)
	}
	e = l.do("PUT", "/blobs/"+contentHash(b), b, octetStream).Expect(t, 403, "quota_exceeded")
	if e.Details["scope"] != "library" || e.Details["quota_bytes"] != float64(30) || e.Details["used_bytes"] != float64(20) {
		t.Errorf("details = %v", e.Details)
	}
	// Content already held costs nothing more, however many versions use it.
	f := l.createFile(l.u.RootID, "a1", a)
	var v dto.VersionMutation
	l.newVersion(f.File.ID.String(), []uuid.UUID{f.File.Heads[0].ID}, a).Want(t, 201).JSON(t, &v)
	if got := l.info().BytesUsed; got != 20 {
		t.Errorf("bytes_used = %d, want 20", got)
	}
}

func TestContentIsPerLibrary(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	alice := newLib(t, srv, "alice@example.com")
	bob := newLib(t, srv, "bob@example.com")
	secret := "alice's private notes"
	hash := alice.upload(secret)
	alice.createFile(alice.u.RootID, "notes.txt", secret)

	// Bob knows the hash, but that grants him nothing.
	if got := bob.missing(hash); len(got) != 1 {
		t.Errorf("bob's missing = %v: another library's content leaked", got)
	}
	body := map[string]any{"id": uuid.NewString(), "parent_id": bob.u.RootID, "name": "stolen.txt", "version": newVersionBodyNoUpload(secret)}
	bob.do("POST", "/files", body).Expect(t, 409, "content_missing")

	// Uploading the bytes is proof enough; they are stored once.
	before := storedObjects(t, srv)
	bob.do("PUT", "/blobs/"+hash, secret, octetStream).Want(t, 201)
	bob.do("POST", "/files", body).Want(t, 201)
	if after := storedObjects(t, srv); after != before {
		t.Errorf("stored objects %d → %d: identical content stored twice", before, after)
	}
}

func TestDownloads(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "downloads@example.com")
	content := "0123456789abcdefghij"
	f := l.createFile(l.u.RootID, "résumé 2026.txt", content)
	fid := f.File.ID.String()
	v1 := f.File.Heads[0].ID
	path := "/files/" + fid + "/content"
	etag := `"` + contentHash(content) + `"`
	hdr := func(kv ...string) func(*testutil.Request) {
		return func(r *testutil.Request) {
			for i := 0; i < len(kv); i += 2 {
				r.Headers[kv[i]] = kv[i+1]
			}
		}
	}

	resp := l.do("GET", path, nil).Want(t, 200)
	if string(resp.Body) != content {
		t.Errorf("body = %q", resp.Body)
	}
	for k, want := range map[string]string{
		"Content-Type": "application/octet-stream", "X-Content-Type-Options": "nosniff", "ETag": etag,
		"Accept-Ranges": "bytes", "Content-Disposition": `attachment; filename*=utf-8''r%C3%A9sum%C3%A9%202026.txt`,
	} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}

	t.Run("ranges", func(t *testing.T) {
		for rng, want := range map[string]string{"bytes=0-4": "01234", "bytes=15-": "fghij", "bytes=-3": "hij", "bytes=18-99": "ij"} {
			resp := l.do("GET", path, nil, hdr("Range", rng)).Want(t, 206)
			if string(resp.Body) != want {
				t.Errorf("%s: body %q, want %q", rng, resp.Body, want)
			}
		}
		resp := l.do("GET", path, nil, hdr("Range", "bytes=0-1,5-6")).Want(t, 206)
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "multipart/byteranges") ||
			!bytes.Contains(resp.Body, []byte("01")) || !bytes.Contains(resp.Body, []byte("56")) {
			t.Errorf("multi-range: %s\n%s", ct, resp.Body)
		}
		resp2 := l.do("GET", path, nil, hdr("Range", "bytes=50-60"))
		resp2.Expect(t, 416, "range_not_satisfiable")
		if got := resp2.Header.Get("Content-Range"); got != "bytes */20" {
			t.Errorf("Content-Range = %q", got)
		}
	})

	t.Run("conditional", func(t *testing.T) {
		l.do("GET", path, nil, hdr("If-None-Match", etag)).Want(t, 304)
		// A stale If-Range means "send it all", not the range.
		resp := l.do("GET", path, nil, hdr("Range", "bytes=0-4", "If-Range", `"`+contentHash("old")+`"`)).Want(t, 200)
		if string(resp.Body) != content {
			t.Errorf("body = %q", resp.Body)
		}
	})

	t.Run("conflicts and versions", func(t *testing.T) {
		var a, b dto.VersionMutation
		l.newVersion(fid, []uuid.UUID{v1}, "edit A").Want(t, 201).JSON(t, &a)
		l.newVersion(fid, []uuid.UUID{v1}, "edit B").Want(t, 201).JSON(t, &b)
		e := l.do("GET", path, nil).Expect(t, 409, "file_conflict")
		if heads, _ := e.Details["heads"].([]any); len(heads) != 2 {
			t.Errorf("details = %v", e.Details)
		}
		for v, want := range map[uuid.UUID]string{v1: content, a.Version.ID: "edit A", b.Version.ID: "edit B"} {
			resp := l.do("GET", "/files/"+fid+"/versions/"+v.String()+"/content", nil).Want(t, 200)
			if string(resp.Body) != want {
				t.Errorf("version %s = %q, want %q", v, resp.Body, want)
			}
			if !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
				t.Errorf("version content Cache-Control = %q", resp.Header.Get("Cache-Control"))
			}
		}
		other := l.createFile(l.u.RootID, "other.txt", "o")
		l.do("GET", "/files/"+other.File.ID.String()+"/versions/"+v1.String()+"/content", nil).Expect(t, 404, "not_found")
	})

	t.Run("deleted files stay downloadable", func(t *testing.T) {
		g := l.createFile(l.u.RootID, "trash.txt", "keep me")
		l.do("DELETE", "/files/"+g.File.ID.String(), nil).Want(t, 200)
		if body := l.do("GET", "/files/"+g.File.ID.String()+"/content", nil).Want(t, 200).Body; string(body) != "keep me" {
			t.Errorf("body = %q", body)
		}
	})

	t.Run("readers download but can't upload", func(t *testing.T) {
		reader := newLib(t, srv, "reader@example.com")
		if err := srv.DB.Exec(`INSERT INTO library_members (library_id, user_id, role) VALUES (?, ?, 'reader')`,
			l.u.LibraryID, reader.u.ID).Error; err != nil {
			t.Fatal(err)
		}
		asReader := &lib{t: t, srv: srv, u: l.u, device: reader.device}
		asReader.u.Access = reader.u.Access
		asReader.do("GET", "/files/"+fid+"/versions/"+v1.String()+"/content", nil).Want(t, 200)
		asReader.do("PUT", "/blobs/"+contentHash("x"), "x", octetStream).Expect(t, 403, "forbidden")
	})
}

func TestGarbageCollection(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "gc@example.com")
	ctx := context.Background()

	used := l.createFile(l.u.RootID, "used.txt", "used content")
	orphan := l.upload("abandoned upload")
	if n := storedObjects(t, srv); n != 2 {
		t.Fatalf("%d stored objects, want 2", n)
	}

	// Within the grace period nothing goes.
	if refs, copies, err := srv.Blobs.CollectGarbage(ctx, time.Hour); err != nil || refs != 0 || copies != 0 {
		t.Fatalf("CollectGarbage(1h) = %d, %d, %v; want nothing collected", refs, copies, err)
	}
	// Past it, only the unused upload goes.
	if refs, copies, err := srv.Blobs.CollectGarbage(ctx, -time.Hour); err != nil || refs != 1 || copies != 1 {
		t.Fatalf("CollectGarbage(past grace) = %d, %d, %v; want 1, 1", refs, copies, err)
	}
	if n := storedObjects(t, srv); n != 1 {
		t.Errorf("%d stored objects after GC, want 1", n)
	}
	if got := l.missing(orphan); len(got) != 1 {
		t.Error("collected content still reported present")
	}
	if got := l.info().BytesUsed; got != int64(len("used content")) {
		t.Errorf("bytes_used = %d after GC, want %d", got, len("used content"))
	}
	if body := l.do("GET", "/files/"+used.File.ID.String()+"/content", nil).Want(t, 200).Body; string(body) != "used content" {
		t.Errorf("used content after GC = %q", body)
	}
	body := map[string]any{"id": uuid.NewString(), "parent_id": l.u.RootID, "name": "late.txt", "version": newVersionBodyNoUpload("abandoned upload")}
	l.do("POST", "/files", body).Expect(t, 409, "content_missing")
}

// An upload cut off halfway stores nothing.
func TestInterruptedUpload(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "interrupt@example.com")
	content := strings.Repeat("z", 1<<20)
	hash := contentHash(content)

	u, _ := url.Parse(srv.URL)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "PUT /api/v1/libraries/%s/blobs/%s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n"+
		"Content-Type: application/octet-stream\r\nContent-Length: %d\r\n\r\n", l.u.LibraryID, hash, u.Host, l.u.Access, len(content))
	_, _ = io.WriteString(conn, content[:len(content)/2])
	time.Sleep(100 * time.Millisecond)
	_ = conn.Close()

	// The server notices the disconnect and cleans up.
	deadline := time.Now().Add(5 * time.Second)
	for storedObjects(t, srv) != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := storedObjects(t, srv); n != 0 {
		t.Errorf("%d objects left after an interrupted upload", n)
	}
	if got := l.missing(hash); len(got) != 1 {
		t.Error("interrupted upload was recorded")
	}
	// And a retry succeeds.
	l.do("PUT", "/blobs/"+hash, content, octetStream).Want(t, 201)
}

// Long uploads, downloads and watch streams outlive the server's
// ReadTimeout, as long as data keeps moving.
func TestLongRequestsOutliveReadTimeout(t *testing.T) {
	t.Parallel()
	const readTimeout = 500 * time.Millisecond
	srv := testutil.NewServerWithReadTimeout(t, readTimeout)
	l := newLib(t, srv, "slow@example.com")
	base := srv.URL + "/api/v1/libraries/" + l.u.LibraryID
	content := strings.Repeat("s", 64<<10)
	hash := contentHash(content)

	t.Run("slow upload", func(t *testing.T) {
		pr, pw := io.Pipe()
		go func() {
			for i := 0; i < 8; i++ { // ~1.2s in all
				time.Sleep(150 * time.Millisecond)
				_, _ = io.WriteString(pw, content[i*len(content)/8:(i+1)*len(content)/8])
			}
			_ = pw.Close()
		}()
		req, _ := http.NewRequest("PUT", base+"/blobs/"+hash, pr)
		req.ContentLength = int64(len(content))
		req.Header.Set("Authorization", "Bearer "+l.u.Access)
		req.Header.Set("Content-Type", "application/octet-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 201 {
			t.Fatalf("slow upload: status %d", resp.StatusCode)
		}
	})

	t.Run("slow download", func(t *testing.T) {
		f := l.createFile(l.u.RootID, "slow.bin", content)
		req, _ := http.NewRequest("GET", base+"/files/"+f.File.ID.String()+"/content", nil)
		req.Header.Set("Authorization", "Bearer "+l.u.Access)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var got bytes.Buffer
		buf := make([]byte, 8<<10)
		start := time.Now()
		for {
			n, err := resp.Body.Read(buf)
			got.Write(buf[:n])
			if err != nil {
				break
			}
			time.Sleep(150 * time.Millisecond) // ~1.2s in all
		}
		if time.Since(start) < 2*readTimeout {
			t.Fatalf("download finished in %v; the test needs it to outlast the read timeout", time.Since(start))
		}
		if got.String() != content {
			t.Errorf("slow download got %d of %d bytes", got.Len(), len(content))
		}
	})

	t.Run("watch", func(t *testing.T) {
		req, _ := http.NewRequest("GET", base+"/sync/watch", nil)
		req.Header.Set("Authorization", "Bearer "+l.u.Access)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		lines := bufio.NewReader(resp.Body)
		next := func() int64 {
			t.Helper()
			for {
				line, err := lines.ReadString('\n')
				if err != nil {
					t.Fatalf("watch stream ended: %v", err)
				}
				if data, ok := strings.CutPrefix(line, "data: "); ok {
					var m struct {
						HeadSeq int64 `json:"head_seq"`
					}
					_ = json.Unmarshal([]byte(data), &m)
					return m.HeadSeq
				}
			}
		}
		first := next()
		time.Sleep(3 * readTimeout)
		l.mkdir(l.u.RootID, "after-timeout")
		if got := next(); got != first+1 {
			t.Errorf("head after a write = %d, want %d", got, first+1)
		}
	})
}
