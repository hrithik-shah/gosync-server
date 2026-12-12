package router_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"gosync/internal/api/dto"
	"gosync/internal/api/router"
	"gosync/internal/chunker"
	"gosync/internal/testutil"
)

func randomBytes(seed uint64, n int) []byte {
	b := make([]byte, n)
	var key [32]byte
	key[0] = byte(seed)
	key[1] = byte(seed >> 8)
	_, _ = rand.NewChaCha8(key).Read(b)
	return b
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// chunkRefs chunks data and returns its chunk list as request JSON.
func chunkRefs(data []byte) []map[string]any {
	refs := []map[string]any{}
	for _, r := range chunker.Split(data) {
		refs = append(refs, map[string]any{"hash": hex.EncodeToString(r.Hash[:]), "size": r.Size})
	}
	return refs
}

// uploadChunks uploads data's missing chunks and returns how many it
// uploaded.
func (l *lib) uploadChunks(data []byte) int {
	l.t.Helper()
	var hashes []string
	for _, r := range chunker.Split(data) {
		hashes = append(hashes, hex.EncodeToString(r.Hash[:]))
	}
	missing := map[string]bool{}
	for _, h := range l.missing(hashes...) {
		missing[h] = true
	}
	n := 0
	for _, r := range chunker.Split(data) {
		h := hex.EncodeToString(r.Hash[:])
		if missing[h] {
			l.do("PUT", "/blobs/"+h, data[r.Offset:r.Offset+r.Size], octetStream).Want(l.t, 201)
			delete(missing, h)
			n++
		}
	}
	return n
}

// chunkedVersion uploads data in chunks and returns a version body that
// uses them.
func (l *lib) chunkedVersion(data []byte) map[string]any {
	l.t.Helper()
	l.uploadChunks(data)
	return map[string]any{"id": uuid.NewString(), "size": len(data), "content_hash": sha(data),
		"mtime": time.Now().UTC().Format(time.RFC3339Nano), "chunks": chunkRefs(data)}
}

func TestChunkedVersions(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "chunks@example.com")
	data := randomBytes(1, 5<<20)
	refs := chunker.Split(data)
	if len(refs) < 3 {
		t.Fatalf("5 MiB made %d chunks", len(refs))
	}

	var f dto.FileMutation
	l.do("POST", "/files", map[string]any{"id": uuid.NewString(), "parent_id": l.u.RootID, "name": "big.bin",
		"version": l.chunkedVersion(data)}).Want(t, 201).JSON(t, &f)
	fileID, v1 := f.File.ID.String(), f.File.Heads[0]
	if v1.ContentHash != sha(data) || v1.Size != int64(len(data)) {
		t.Fatalf("version = %+v", v1)
	}
	if got := l.info().BytesUsed; got != int64(len(data)) {
		t.Errorf("bytes_used = %d, want %d", got, len(data))
	}

	t.Run("chunk list", func(t *testing.T) {
		var out dto.VersionChunks
		l.do("GET", "/files/"+fileID+"/versions/"+v1.ID.String()+"/chunks", nil).Want(t, 200).JSON(t, &out)
		if len(out.Chunks) != len(refs) {
			t.Fatalf("%d chunks, want %d", len(out.Chunks), len(refs))
		}
		for i, c := range out.Chunks {
			if c.Hash != hex.EncodeToString(refs[i].Hash[:]) || c.Size != refs[i].Size || c.Offset != refs[i].Offset {
				t.Errorf("chunk %d = %+v, want %+v", i, c, refs[i])
			}
		}
	})

	t.Run("whole download", func(t *testing.T) {
		body := l.do("GET", "/files/"+fileID+"/content", nil).Want(t, 200).Body
		if !bytes.Equal(body, data) {
			t.Fatalf("downloaded %d bytes that don't match the %d uploaded", len(body), len(data))
		}
		// A range across a chunk boundary.
		cut := refs[1].Offset
		r := l.do("GET", "/files/"+fileID+"/content", nil, func(r *testutil.Request) {
			r.Headers["Range"] = "bytes=" + jsonNum(cut-10) + "-" + jsonNum(cut+9)
		}).Want(t, 206)
		if !bytes.Equal(r.Body, data[cut-10:cut+10]) {
			t.Error("range across a chunk boundary has the wrong bytes")
		}
	})

	t.Run("one chunk", func(t *testing.T) {
		c := refs[1]
		h := hex.EncodeToString(c.Hash[:])
		r := l.do("GET", "/blobs/"+h, nil).Want(t, 200)
		if !bytes.Equal(r.Body, data[c.Offset:c.Offset+c.Size]) {
			t.Fatal("chunk download has the wrong bytes")
		}
		if r.Header.Get("ETag") != `"`+h+`"` || !strings.Contains(r.Header.Get("Cache-Control"), "immutable") {
			t.Errorf("headers = %v", r.Header)
		}
		r = l.do("GET", "/blobs/"+h, nil, func(r *testutil.Request) { r.Headers["Range"] = "bytes=0-99" }).Want(t, 206)
		if !bytes.Equal(r.Body, data[c.Offset:c.Offset+100]) {
			t.Error("chunk range has the wrong bytes")
		}
		l.do("GET", "/blobs/"+contentHash("never uploaded"), nil).Expect(t, 404, "not_found")
		l.do("GET", "/blobs/NOTAHASH", nil, invalid).Expect(t, 400, "invalid_request")

		// Another library can't fetch it, though the server stores it.
		other := newLib(t, srv, "chunks-other@example.com")
		other.do("GET", "/blobs/"+h, nil).Expect(t, 404, "not_found")
	})

	t.Run("a small edit uploads one chunk", func(t *testing.T) {
		edited := bytes.Clone(data)
		edited[3<<20] ^= 0xff
		if n := l.uploadChunks(edited); n != 1 {
			t.Fatalf("uploaded %d chunks for a one-byte edit, want 1", n)
		}
		body := map[string]any{"id": uuid.NewString(), "size": len(edited), "content_hash": sha(edited),
			"mtime": time.Now().UTC().Format(time.RFC3339Nano), "chunks": chunkRefs(edited),
			"parent_version_ids": []string{v1.ID.String()}}
		var out dto.VersionMutation
		l.do("POST", "/files/"+fileID+"/versions", body).Want(t, 201).JSON(t, &out)
		got := l.do("GET", "/files/"+fileID+"/content", nil).Want(t, 200).Body
		if !bytes.Equal(got, edited) {
			t.Fatal("edited version downloads the wrong bytes")
		}
		// The old version still downloads whole.
		got = l.do("GET", "/files/"+fileID+"/versions/"+v1.ID.String()+"/content", nil).Want(t, 200).Body
		if !bytes.Equal(got, data) {
			t.Fatal("old version changed")
		}
	})

	t.Run("bad chunk lists", func(t *testing.T) {
		small := randomBytes(2, 3<<20)
		if n := len(chunker.Split(small)); n < 2 || n > 12 {
			t.Fatalf("3 MiB made %d chunks", n)
		}
		base := func() map[string]any {
			return l.chunkedVersion(small)
		}
		post := func(v map[string]any, mods ...func(*testutil.Request)) *testutil.Response {
			var cur dto.File
			l.do("GET", "/files/"+fileID, nil).Want(t, 200).JSON(t, &cur)
			v["parent_version_ids"] = []string{cur.Heads[0].ID.String()}
			return l.do("POST", "/files/"+fileID+"/versions", v, mods...)
		}
		expectRule := func(e testutil.ErrorBody, field, rule string) {
			t.Helper()
			if e.Details["field"] != field || e.Details["rule"] != rule {
				t.Errorf("details = %v, want field %s rule %s", e.Details, field, rule)
			}
		}

		v := base()
		v["size"] = len(small) + 1
		expectRule(post(v).Expect(t, 400, "invalid_request"), "chunks", "chunk_sizes")

		v = base()
		v["size"], v["content_hash"] = 10, contentHash("0123456789")
		v["chunks"] = []map[string]any{{"hash": contentHash("01234"), "size": 5}, {"hash": contentHash("56789"), "size": 5}}
		expectRule(post(v).Expect(t, 400, "invalid_request"), "chunks", "chunk_count")

		v = base()
		v["size"] = 5
		v["chunks"] = []map[string]any{{"hash": l.upload("hello"), "size": 5}}
		v["content_hash"] = contentHash("world")
		expectRule(post(v).Expect(t, 400, "invalid_request"), "chunks", "chunk_hash")

		v = base()
		chunks := v["chunks"].([]map[string]any)
		chunks[0]["size"] = chunks[0]["size"].(int64) - 1
		chunks[1]["size"] = chunks[1]["size"].(int64) + 1
		expectRule(post(v).Expect(t, 400, "invalid_request"), "chunks[0].size", "content_size")

		v = base()
		chunks = v["chunks"].([]map[string]any)
		ghost1, ghost2 := contentHash("ghost one"), contentHash("ghost two")
		chunks[0]["hash"], chunks[1]["hash"] = ghost2, ghost1
		e := post(v).Expect(t, 409, "content_missing")
		if m, _ := e.Details["missing"].([]any); len(m) != 2 || m[0] != ghost2 || m[1] != ghost1 {
			t.Errorf("missing = %v, want both ghosts in list order", e.Details["missing"])
		}

		v = base()
		v["chunks"].([]map[string]any)[0]["size"] = 0
		post(v, invalid).Expect(t, 400, "invalid_request")

		// File creation names its fields under version.
		v = base()
		v["size"] = len(small) - 1
		delete(v, "parent_version_ids")
		e = l.do("POST", "/files", map[string]any{"id": uuid.NewString(), "parent_id": l.u.RootID, "name": "bad.bin", "version": v}).
			Expect(t, 400, "invalid_request")
		expectRule(e, "version.chunks", "chunk_sizes")
	})

	t.Run("protocol info", func(t *testing.T) {
		var info map[string]any
		srv.API.Do(testutil.Request{Method: "GET", Path: "/meta/protocol"}).Want(t, 200).JSON(t, &info)
		if info["chunk_scheme"] != chunker.Scheme || info["chunk_min_size"] != float64(chunker.MinSize) {
			t.Errorf("info = %v", info)
		}
	})
}

// TestVersionBodyLimit checks the longest chunk list a maximum-size file
// can have fits the body limit for creating a version.
func TestVersionBodyLimit(t *testing.T) {
	t.Parallel()
	const maxFile = 10 << 30
	n := maxFile/chunker.MinSize + 1
	chunks := make([]map[string]any, n)
	for i := range chunks {
		chunks[i] = map[string]any{"hash": strings.Repeat("a", 64), "size": int64(chunker.MaxSize)}
	}
	body, err := json.Marshal(map[string]any{"id": uuid.NewString(), "size": int64(maxFile), "content_hash": strings.Repeat("b", 64),
		"mtime": time.Now().UTC(), "chunks": chunks, "parent_version_ids": []string{uuid.NewString()}, "squash": true})
	if err != nil {
		t.Fatal(err)
	}
	if limit := router.VersionBodyLimit(maxFile); int64(len(body)) > limit {
		t.Fatalf("%d chunks take %d bytes, over the %d-byte limit", n, len(body), limit)
	}
}

func (l *lib) head(fileID string) dto.Version {
	l.t.Helper()
	var f dto.File
	l.do("GET", "/files/"+fileID, nil).Want(l.t, 200).JSON(l.t, &f)
	if len(f.Heads) != 1 {
		l.t.Fatalf("file has %d heads", len(f.Heads))
	}
	return f.Heads[0]
}

// edit adds a version of content on parents, asking to squash.
func (l *lib) edit(fileID string, parents []uuid.UUID, content string, squash bool) dto.VersionMutation {
	l.t.Helper()
	body := l.newVersionBody(content)
	body["parent_version_ids"], body["squash"] = parents, squash
	var out dto.VersionMutation
	l.do("POST", "/files/"+fileID+"/versions", body).Want(l.t, 201).JSON(l.t, &out)
	return out
}

func (l *lib) history(fileID string) []uuid.UUID {
	l.t.Helper()
	var page dto.VersionPage
	l.do("GET", "/files/"+fileID+"/versions", nil).Want(l.t, 200).JSON(l.t, &page)
	ids := make([]uuid.UUID, len(page.Versions))
	for i, v := range page.Versions {
		ids[i] = v.ID
	}
	return ids
}

func ids(vs ...uuid.UUID) []uuid.UUID { return vs }

func TestSquash(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "squash@example.com")
	f := l.createFile(l.u.RootID, "notes.txt", "v1")
	fileID, v1 := f.File.ID.String(), f.File.Heads[0].ID

	v2 := l.edit(fileID, ids(v1), "v2", false)
	if v2.SquashedVersionID != nil {
		t.Fatal("a version asked not to squash squashed")
	}

	t.Run("squash replaces the head", func(t *testing.T) {
		v3 := l.edit(fileID, ids(v2.Version.ID), "v3", true)
		if v3.SquashedVersionID == nil || *v3.SquashedVersionID != v2.Version.ID {
			t.Fatalf("squashed_version_id = %v, want %s", v3.SquashedVersionID, v2.Version.ID)
		}
		if p := v3.Version.ParentVersionIDs; len(p) != 1 || p[0] != v1 {
			t.Errorf("parents = %v, want the squashed version's parent %s", p, v1)
		}
		v4 := l.edit(fileID, ids(v3.Version.ID), "v4", true)
		if v4.SquashedVersionID == nil || *v4.SquashedVersionID != v3.Version.ID {
			t.Fatalf("second squash: squashed_version_id = %v", v4.SquashedVersionID)
		}
		if h := l.history(fileID); len(h) != 2 || h[0] != v4.Version.ID || h[1] != v1 {
			t.Errorf("history = %v, want [v4 v1]", h)
		}
		if l.head(fileID).ID != v4.Version.ID {
			t.Error("v4 isn't the head")
		}

		// The squashed version still resolves, without content.
		var got dto.Version
		l.do("GET", "/files/"+fileID+"/versions/"+v3.Version.ID.String(), nil).Want(t, 200).JSON(t, &got)
		if got.SquashedInto == nil || *got.SquashedInto != v4.Version.ID {
			t.Errorf("squashed_into = %v, want %s", got.SquashedInto, v4.Version.ID)
		}
		base := "/files/" + fileID + "/versions/" + v3.Version.ID.String()
		e := l.do("GET", base+"/content", nil).Expect(t, 410, "version_squashed")
		if e.Details["squashed_into"] != v4.Version.ID.String() {
			t.Errorf("details = %v", e.Details)
		}
		l.do("GET", base+"/chunks", nil).Expect(t, 410, "version_squashed")
		l.do("POST", base+"/download-link", nil).Expect(t, 410, "version_squashed")

		// Other clients learn of it from the event.
		var page dto.EventPage
		l.do("GET", "/sync/events?after=0", nil).Want(t, 200).JSON(t, &page)
		last := page.Events[len(page.Events)-1]
		var p dto.VersionCreatedPayload
		if err := json.Unmarshal(last.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if p.SquashedVersionID == nil || *p.SquashedVersionID != v3.Version.ID {
			t.Errorf("event payload = %s", last.Payload)
		}

		// A retry answers as the original did.
		body := newVersionBodyNoUpload("v4")
		body["id"], body["mtime"] = v4.Version.ID, v4.Version.Mtime.Format(time.RFC3339Nano)
		body["parent_version_ids"], body["squash"] = ids(v3.Version.ID), true
		var replay dto.VersionMutation
		l.do("POST", "/files/"+fileID+"/versions", body).Want(t, 200).JSON(t, &replay)
		if replay.SquashedVersionID == nil || *replay.SquashedVersionID != v3.Version.ID || replay.Version.ParentVersionIDs[0] != v1 {
			t.Errorf("replay = %+v", replay)
		}
	})

	t.Run("rules that refuse a squash", func(t *testing.T) {
		head := l.head(fileID).ID
		other := srv.AddDevice(t, l.u, "phone")
		l2 := &lib{t: t, srv: srv, u: l.u, device: other}
		// Another device's version is never squashed.
		v := l2.edit(fileID, ids(head), "from the phone", true)
		if v.SquashedVersionID != nil {
			t.Error("squashed another device's version")
		}
		// Nor is a parent that is no longer a head: that's a fork.
		v = l.edit(fileID, ids(head), "stale base", true)
		if v.SquashedVersionID != nil || !v.File.Conflict {
			t.Errorf("stale squash: squashed=%v conflict=%v", v.SquashedVersionID, v.File.Conflict)
		}
		// A merge keeps its record of the conflict...
		var heads []uuid.UUID
		for _, h := range v.File.Heads {
			heads = append(heads, h.ID)
		}
		merge := l.edit(fileID, heads, "merged", true)
		if merge.SquashedVersionID != nil || merge.File.Conflict {
			t.Fatalf("merge: squashed=%v conflict=%v", merge.SquashedVersionID, merge.File.Conflict)
		}
		// ...and isn't squashed afterwards.
		after := l.edit(fileID, ids(merge.Version.ID), "after merge", true)
		if after.SquashedVersionID != nil {
			t.Error("squashed a merge")
		}
	})

	t.Run("an offline edit on a squashed version forks", func(t *testing.T) {
		g := l.createFile(l.u.RootID, "shared.txt", "base")
		gID := g.File.ID.String()
		a := l.edit(gID, ids(g.File.Heads[0].ID), "a1", false)
		// The phone has a1 as its base. The laptop squashes a1.
		a2 := l.edit(gID, ids(a.Version.ID), "a2", true)
		if a2.SquashedVersionID == nil {
			t.Fatal("no squash")
		}
		phone := &lib{t: t, srv: srv, u: l.u, device: srv.AddDevice(t, l.u, "tablet")}
		b := phone.edit(gID, ids(a.Version.ID), "b1", false)
		if !b.File.Conflict || len(b.File.Heads) != 2 {
			t.Fatalf("offline edit: conflict=%v heads=%d", b.File.Conflict, len(b.File.Heads))
		}
		if p := b.Version.ParentVersionIDs; len(p) != 1 || p[0] != g.File.Heads[0].ID {
			t.Errorf("parents = %v, want the squashed version's parent", p)
		}
	})

	t.Run("squashed content is collected", func(t *testing.T) {
		// Collect what earlier squashes freed, so only this one counts.
		if _, _, err := srv.Blobs.CollectGarbage(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
		h := l.createFile(l.u.RootID, "draft.txt", "draft 0")
		hID := h.File.ID.String()
		d1 := l.edit(hID, ids(h.File.Heads[0].ID), "draft 1 has unique content", false)
		l.edit(hID, ids(d1.Version.ID), "draft 2", true)
		before := l.info().BytesUsed
		if _, _, err := srv.Blobs.CollectGarbage(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
		if m := l.missing(contentHash("draft 1 has unique content"), contentHash("draft 2")); len(m) != 1 || m[0] != contentHash("draft 1 has unique content") {
			t.Errorf("missing after GC = %v, want only the squashed version's content", m)
		}
		if after := l.info().BytesUsed; after != before-int64(len("draft 1 has unique content")) {
			t.Errorf("bytes_used %d → %d", before, after)
		}
	})
}

func TestSquashWindow(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t, func(d *router.Deps) { d.Files.SetVersionRules(0, 50*time.Millisecond) })
	l := newLib(t, srv, "window@example.com")
	f := l.createFile(l.u.RootID, "a.txt", "1")
	v := l.edit(f.File.ID.String(), ids(f.File.Heads[0].ID), "2", false)
	time.Sleep(100 * time.Millisecond)
	if got := l.edit(f.File.ID.String(), ids(v.Version.ID), "3", true); got.SquashedVersionID != nil {
		t.Error("squashed a version older than MAX_SQUASH_WINDOW")
	}
}

func TestVersionRate(t *testing.T) {
	t.Parallel()
	// Wide enough that a loaded test machine still sends the second
	// version inside it.
	const interval = 3 * time.Second
	srv := testutil.NewServer(t, func(d *router.Deps) { d.Files.SetVersionRules(interval, time.Hour) })
	l := newLib(t, srv, "rate@example.com")
	body := l.newVersionBody("2")
	f := l.createFile(l.u.RootID, "fast.txt", "1")
	fileID, v1 := f.File.ID.String(), f.File.Heads[0].ID

	body["parent_version_ids"] = ids(v1)
	r := l.do("POST", "/files/"+fileID+"/versions", body)
	e := r.Expect(t, 429, "rate_limited")
	if e.Details["reason"] != "version_rate" || r.Header.Get("Retry-After") == "" {
		t.Errorf("details = %v, Retry-After = %q", e.Details, r.Header.Get("Retry-After"))
	}

	// Another device isn't held back.
	phone := &lib{t: t, srv: srv, u: l.u, device: srv.AddDevice(t, l.u, "phone")}
	accepted := phone.edit(fileID, ids(v1), "from the phone", false)
	// A retry of an accepted version isn't a new version.
	retry := l.newVersionBody("from the phone")
	retry["id"], retry["mtime"] = accepted.Version.ID, accepted.Version.Mtime.Format(time.RFC3339Nano)
	retry["parent_version_ids"] = ids(v1)
	phone.do("POST", "/files/"+fileID+"/versions", retry).Want(t, 200)

	time.Sleep(interval)
	body["parent_version_ids"] = ids(accepted.Version.ID)
	l.do("POST", "/files/"+fileID+"/versions", body).Want(t, 201)
}

func TestContentCheck(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "verify@example.com")
	ctx := context.Background()

	// Versions uploaded whole were checked by their upload.
	l.createFile(l.u.RootID, "whole.txt", "whole")
	if n, _, err := srv.Blobs.VerifyContent(ctx, 10, 0); err != nil || n != 0 {
		t.Fatalf("checked %d single-chunk versions (err %v), want 0", n, err)
	}

	good := randomBytes(3, 3<<20)
	l.do("POST", "/files", map[string]any{"id": uuid.NewString(), "parent_id": l.u.RootID, "name": "good.bin",
		"version": l.chunkedVersion(good)}).Want(t, 201)
	// The server trusts content_hash when the version is created...
	bad := l.chunkedVersion(randomBytes(4, 3<<20))
	bad["content_hash"] = sha([]byte("not this file"))
	var badFile dto.FileMutation
	l.do("POST", "/files", map[string]any{"id": uuid.NewString(), "parent_id": l.u.RootID, "name": "bad.bin", "version": bad}).
		Want(t, 201).JSON(t, &badFile)

	// ...and the check finds the lie.
	checked, failed, err := srv.Blobs.VerifyContent(ctx, 10, 0)
	if err != nil || checked != 2 || failed != 1 {
		t.Fatalf("checked %d, failed %d, err %v; want 2, 1", checked, failed, err)
	}
	var ok []*bool
	srv.DB.Raw(`SELECT content_ok FROM file_versions WHERE id = ?`, badFile.File.Heads[0].ID).Scan(&ok)
	if len(ok) != 1 || ok[0] == nil || *ok[0] {
		t.Errorf("content_ok = %v, want false", ok)
	}
	if n, _, _ := srv.Blobs.VerifyContent(ctx, 10, 0); n != 0 {
		t.Errorf("checked %d versions a second time", n)
	}
}

// TestContentCheckInParallel runs the check from several "instances" at
// once: each version must be checked exactly once.
func TestContentCheckInParallel(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "verify-parallel@example.com")
	const files = 8
	for i := range files {
		data := randomBytes(uint64(10+i), 3<<20)
		if len(chunker.Split(data)) < 2 {
			t.Fatal("test file is a single chunk")
		}
		l.do("POST", "/files", map[string]any{"id": uuid.NewString(), "parent_id": l.u.RootID, "name": "f" + jsonNum(int64(i)),
			"version": l.chunkedVersion(data)}).Want(t, 201)
	}
	var mu sync.Mutex
	total := 0
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			n, failed, err := srv.Blobs.VerifyContent(context.Background(), files, 0)
			if err != nil || failed != 0 {
				t.Errorf("err %v, failed %d", err, failed)
			}
			mu.Lock()
			total += n
			mu.Unlock()
		})
	}
	wg.Wait()
	if total != files {
		t.Fatalf("checked %d versions across instances, want %d", total, files)
	}
}
