package router_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"gosync/internal/api/dto"
	"gosync/internal/api/router"
	"gosync/internal/merkle"
	"gosync/internal/testutil"
)

// lib is a user's default library, used through one registered device.
type lib struct {
	t      *testing.T
	srv    *testutil.Server
	u      testutil.User
	device string
}

func newLib(t *testing.T, srv *testutil.Server, email string) *lib {
	t.Helper()
	u := srv.SignUp(t, email)
	return &lib{t: t, srv: srv, u: u, device: srv.AddDevice(t, u, "laptop")}
}

// do calls path under /libraries/{library_id} with the user's token and
// device.
func (l *lib) do(method, path string, body any, mods ...func(*testutil.Request)) *testutil.Response {
	l.t.Helper()
	r := testutil.Request{Method: method, Path: "/libraries/" + l.u.LibraryID + path, Body: body, Token: l.u.Access,
		Headers: map[string]string{"X-Device-ID": l.device}}
	for _, m := range mods {
		m(&r)
	}
	return l.srv.API.Do(r)
}

func invalid(r *testutil.Request) { r.Invalid = true }

func ifMatch(seq int64) func(*testutil.Request) {
	return func(r *testutil.Request) { r.Headers["If-Match"] = `"` + jsonNum(seq) + `"` }
}

func jsonNum(n int64) string { return strconv.FormatInt(n, 10) }

func contentHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func (l *lib) mkdir(parent, name string) dto.DirectoryMutation {
	l.t.Helper()
	var out dto.DirectoryMutation
	l.do("POST", "/directories", map[string]string{"id": uuid.NewString(), "parent_id": parent, "name": name}).
		Want(l.t, 201).JSON(l.t, &out)
	return out
}

// upload puts content into the library and returns its hash.
func (l *lib) upload(content string) string {
	l.t.Helper()
	hash := contentHash(content)
	if resp := l.do("PUT", "/blobs/"+hash, content, octetStream); resp.Status != 201 && resp.Status != 200 {
		l.t.Fatalf("upload: status %d: %s", resp.Status, resp.Body)
	}
	return hash
}

func octetStream(r *testutil.Request) { r.ContentType = "application/octet-stream" }

// newVersionBody uploads content and returns a version body using it.
func (l *lib) newVersionBody(content string) map[string]any {
	l.t.Helper()
	l.upload(content)
	return newVersionBodyNoUpload(content)
}

func newVersionBodyNoUpload(content string) map[string]any {
	return map[string]any{"id": uuid.NewString(), "size": len(content), "content_hash": contentHash(content),
		"mtime": time.Now().UTC().Format(time.RFC3339Nano)}
}

func (l *lib) createFile(parent, name, content string) dto.FileMutation {
	l.t.Helper()
	var out dto.FileMutation
	l.do("POST", "/files", map[string]any{"id": uuid.NewString(), "parent_id": parent, "name": name,
		"version": l.newVersionBody(content)}).Want(l.t, 201).JSON(l.t, &out)
	return out
}

func (l *lib) newVersion(fileID string, parents []uuid.UUID, content string) *testutil.Response {
	l.t.Helper()
	body := l.newVersionBody(content)
	body["parent_version_ids"] = parents
	return l.do("POST", "/files/"+fileID+"/versions", body)
}

func (l *lib) rootHash() string {
	l.t.Helper()
	var info struct {
		RootHash string `json:"root_hash"`
		HeadSeq  int64  `json:"head_seq"`
	}
	l.srv.API.Do(testutil.Request{Method: "GET", Path: "/libraries/" + l.u.LibraryID, Token: l.u.Access}).Want(l.t, 200).JSON(l.t, &info)
	return info.RootHash
}

func TestDirectories(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "dirs@example.com")
	root := l.u.RootID

	id := uuid.NewString()
	create := map[string]string{"id": id, "parent_id": root, "name": "Documents"}
	var created dto.DirectoryMutation
	l.do("POST", "/directories", create).Want(t, 201).JSON(t, &created)
	if created.Seq != 1 || created.Directory.Name != "Documents" || created.Directory.MerkleHash != merkle.EmptyDirHash.String() {
		t.Fatalf("created = %+v", created)
	}

	t.Run("replay returns the original seq", func(t *testing.T) {
		var replay dto.DirectoryMutation
		l.do("POST", "/directories", create).Want(t, 200).JSON(t, &replay)
		if replay.Seq != created.Seq {
			t.Errorf("replay seq = %d, want %d", replay.Seq, created.Seq)
		}
		l.do("POST", "/directories", map[string]string{"id": id, "parent_id": root, "name": "Other"}).Expect(t, 409, "id_conflict")
	})

	t.Run("name rules", func(t *testing.T) {
		for _, name := range []string{"a/b", ".", "..", "nul\x00", "é" /* NFD é */, strings.Repeat("x", 256)} {
			l.do("POST", "/directories", map[string]string{"id": uuid.NewString(), "parent_id": root, "name": name}, invalid).
				Expect(t, 400, "invalid_name")
		}
	})

	t.Run("names are unique across files and directories", func(t *testing.T) {
		e := l.do("POST", "/files", map[string]any{"id": uuid.NewString(), "parent_id": root, "name": "Documents",
			"version": newVersionBodyNoUpload("x")}).Expect(t, 409, "name_conflict")
		if e.Details["existing_type"] != "directory" || e.Details["existing_id"] != id {
			t.Errorf("details = %v", e.Details)
		}
		l.do("POST", "/directories", map[string]string{"id": uuid.NewString(), "parent_id": root, "name": "documents"}).
			Want(t, 201) // case-sensitive
	})

	t.Run("get sets ETag", func(t *testing.T) {
		resp := l.do("GET", "/directories/"+id, nil).Want(t, 200)
		if got := resp.Header.Get("ETag"); got != `"1"` {
			t.Errorf("ETag = %q, want \"1\"", got)
		}
	})

	sub := l.mkdir(id, "Sub")

	t.Run("rename and move", func(t *testing.T) {
		other := l.mkdir(root, "Other")
		var out dto.DirectoryMutation
		l.do("PATCH", "/directories/"+sub.Directory.ID.String(), map[string]string{"name": "Moved", "parent_id": other.Directory.ID.String()}).
			Want(t, 200).JSON(t, &out)
		if out.Directory.Name != "Moved" || *out.Directory.ParentID != other.Directory.ID || out.Seq != out.Directory.UpdatedSeq {
			t.Errorf("after rename+move: %+v", out)
		}
		// Renaming then moving is two events, the response carrying the second.
		var page dto.EventPage
		l.do("GET", "/sync/events?after="+jsonNum(out.Seq-2), nil).Want(t, 200).JSON(t, &page)
		if len(page.Events) != 2 || page.Events[0].Type != "dir_renamed" || page.Events[1].Type != "dir_moved" {
			t.Errorf("events = %+v", page.Events)
		}

		// Same values again: no-op, no event.
		var again dto.DirectoryMutation
		l.do("PATCH", "/directories/"+sub.Directory.ID.String(), map[string]string{"name": "Moved"}).Want(t, 200).JSON(t, &again)
		if again.Seq != out.Seq {
			t.Errorf("no-op seq = %d, want %d", again.Seq, out.Seq)
		}

		l.do("PATCH", "/directories/"+other.Directory.ID.String(), map[string]string{"parent_id": sub.Directory.ID.String()}).
			Expect(t, 409, "cycle")
		l.do("PATCH", "/directories/"+other.Directory.ID.String(), map[string]string{"parent_id": other.Directory.ID.String()}).
			Expect(t, 409, "cycle")
		l.do("PATCH", "/directories/"+root, map[string]string{"name": "x"}).Expect(t, 400, "invalid_target")
		l.do("PATCH", "/directories/"+id, map[string]string{}, invalid).Expect(t, 400, "invalid_request")
	})

	t.Run("If-Match", func(t *testing.T) {
		var d dto.Directory
		l.do("GET", "/directories/"+id, nil).Want(t, 200).JSON(t, &d)
		e := l.do("PATCH", "/directories/"+id, map[string]string{"name": "Docs"}, ifMatch(d.UpdatedSeq-1)).
			Expect(t, 412, "precondition_failed")
		if cur, _ := e.Details["current"].(map[string]any); cur["name"] != "Documents" {
			t.Errorf("details.current = %v", e.Details["current"])
		}
		l.do("PATCH", "/directories/"+id, map[string]string{"name": "Docs"}, ifMatch(d.UpdatedSeq)).Want(t, 200)
	})

	t.Run("delete and restore", func(t *testing.T) {
		parent := l.mkdir(root, "Trash me")
		child := l.mkdir(parent.Directory.ID.String(), "child")
		file := l.createFile(child.Directory.ID.String(), "f.txt", "hello")
		before := l.rootHash()

		var del dto.DirectoryMutation
		l.do("DELETE", "/directories/"+parent.Directory.ID.String(), nil).Want(t, 200).JSON(t, &del)
		if del.Directory.DeletedAt == nil {
			t.Fatal("deleted_at not set")
		}
		var again dto.DirectoryMutation
		l.do("DELETE", "/directories/"+parent.Directory.ID.String(), nil).Want(t, 200).JSON(t, &again)
		if again.Seq != del.Seq {
			t.Errorf("second delete seq = %d, want %d", again.Seq, del.Seq)
		}

		// The whole subtree is tombstoned, with one event.
		var f dto.File
		l.do("GET", "/files/"+file.File.ID.String(), nil).Want(t, 200).JSON(t, &f)
		if f.DeletedAt == nil {
			t.Error("file in deleted subtree is live")
		}
		l.do("PATCH", "/directories/"+child.Directory.ID.String(), map[string]string{"name": "x"}).Expect(t, 409, "directory_deleted")
		l.do("POST", "/directories", map[string]string{"id": uuid.NewString(), "parent_id": child.Directory.ID.String(), "name": "x"}).
			Expect(t, 409, "parent_deleted")

		// Restoring the child alone leaves the parent deleted, so it needs a new home.
		l.do("POST", "/directories/"+child.Directory.ID.String()+"/restore", nil).Expect(t, 409, "parent_deleted")

		var restored dto.DirectoryMutation
		l.do("POST", "/directories/"+parent.Directory.ID.String()+"/restore", nil).Want(t, 200).JSON(t, &restored)
		if restored.Directory.DeletedAt != nil {
			t.Error("still deleted after restore")
		}
		l.do("GET", "/files/"+file.File.ID.String(), nil).Want(t, 200).JSON(t, &f)
		if f.DeletedAt != nil {
			t.Error("subtree file not restored")
		}
		if got := l.rootHash(); got != before {
			t.Errorf("root hash after delete+restore = %s, want %s", got, before)
		}
		var noop dto.DirectoryMutation
		l.do("POST", "/directories/"+parent.Directory.ID.String()+"/restore", nil).Want(t, 200).JSON(t, &noop)
		if noop.Seq != restored.Seq {
			t.Errorf("restoring a live directory made seq %d, want %d", noop.Seq, restored.Seq)
		}
		l.do("DELETE", "/directories/"+root, nil).Expect(t, 400, "invalid_target")
	})

	t.Run("restore into a taken name", func(t *testing.T) {
		d := l.mkdir(root, "Clash")
		l.do("DELETE", "/directories/"+d.Directory.ID.String(), nil).Want(t, 200)
		l.mkdir(root, "Clash")
		l.do("POST", "/directories/"+d.Directory.ID.String()+"/restore", nil).Expect(t, 409, "name_conflict")
		var out dto.DirectoryMutation
		l.do("POST", "/directories/"+d.Directory.ID.String()+"/restore", map[string]string{"name": "Clash 2"}).Want(t, 200).JSON(t, &out)
		if out.Directory.Name != "Clash 2" {
			t.Errorf("restored name = %q", out.Directory.Name)
		}
	})

	t.Run("children", func(t *testing.T) {
		p := l.mkdir(root, "Listing")
		pid := p.Directory.ID.String()
		for _, n := range []string{"b", "a", "C"} {
			l.mkdir(pid, n)
		}
		l.createFile(pid, "b.txt", "x")
		gone := l.mkdir(pid, "gone")
		l.do("DELETE", "/directories/"+gone.Directory.ID.String(), nil).Want(t, 200)

		names := func(page dto.ChildPage) (out []string) {
			for _, e := range page.Entries {
				if e.Directory != nil {
					out = append(out, e.Directory.Name)
				} else {
					out = append(out, e.File.Name)
				}
			}
			return out
		}
		var page dto.ChildPage
		l.do("GET", "/directories/"+pid+"/children", nil).Want(t, 200).JSON(t, &page)
		if got := strings.Join(names(page), ","); got != "C,a,b,b.txt" { // byte order
			t.Errorf("children = %s", got)
		}

		var all []string
		cursor := ""
		for {
			var p dto.ChildPage
			l.do("GET", "/directories/"+pid+"/children?limit=2&include_deleted=true&cursor="+cursor, nil).Want(t, 200).JSON(t, &p)
			all = append(all, names(p)...)
			if p.NextCursor == nil {
				break
			}
			cursor = *p.NextCursor
		}
		if got := strings.Join(all, ","); got != "C,a,b,b.txt,gone" {
			t.Errorf("paged children = %s", got)
		}
		l.do("GET", "/directories/"+pid+"/children?cursor=garbage", nil).Expect(t, 400, "invalid_request")
	})
}

func TestFilesAndVersions(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "files@example.com")
	root := l.u.RootID

	f := l.createFile(root, "notes.txt", "v1")
	fid := f.File.ID.String()
	v1 := f.File.Heads[0].ID
	if len(f.File.Heads) != 1 || f.File.Conflict || f.File.Heads[0].DeviceID == nil || f.File.Heads[0].DeviceID.String() != l.device {
		t.Fatalf("created file = %+v", f.File)
	}

	var ff dto.VersionMutation
	l.newVersion(fid, []uuid.UUID{v1}, "v2").Want(t, 201).JSON(t, &ff)
	v2 := ff.Version.ID
	if len(ff.File.Heads) != 1 || ff.File.Heads[0].ID != v2 || ff.File.Conflict {
		t.Fatalf("fast-forward: %+v", ff.File)
	}

	// Another device edits from v1 too: a fork, not a rejection.
	var fork dto.VersionMutation
	l.newVersion(fid, []uuid.UUID{v1}, "v2'").Want(t, 201).JSON(t, &fork)
	if len(fork.File.Heads) != 2 || !fork.File.Conflict {
		t.Fatalf("fork: %+v", fork.File)
	}

	var page dto.EventPage
	l.do("GET", "/sync/events?after="+jsonNum(fork.Seq-1), nil).Want(t, 200).JSON(t, &page)
	var payload dto.VersionCreatedPayload
	if err := json.Unmarshal(page.Events[0].Payload, &payload); err != nil || !payload.Conflict || len(payload.Heads) != 2 {
		t.Errorf("version_created payload = %s", page.Events[0].Payload)
	}

	var merge dto.VersionMutation
	l.newVersion(fid, []uuid.UUID{v2, fork.Version.ID}, "merged").Want(t, 201).JSON(t, &merge)
	if len(merge.File.Heads) != 1 || merge.File.Conflict || len(merge.Version.ParentVersionIDs) != 2 {
		t.Fatalf("merge: %+v", merge)
	}

	t.Run("version replay and conflicts", func(t *testing.T) {
		body := l.newVersionBody("again")
		body["parent_version_ids"] = []uuid.UUID{merge.Version.ID}
		var first, second dto.VersionMutation
		l.do("POST", "/files/"+fid+"/versions", body).Want(t, 201).JSON(t, &first)
		l.do("POST", "/files/"+fid+"/versions", body).Want(t, 200).JSON(t, &second)
		if second.Seq != first.Seq {
			t.Errorf("replay seq = %d, want %d", second.Seq, first.Seq)
		}
		body["size"] = 999
		l.do("POST", "/files/"+fid+"/versions", body).Expect(t, 409, "id_conflict")

		other := l.createFile(root, "other.txt", "o")
		l.newVersion(fid, []uuid.UUID{other.File.Heads[0].ID}, "x").Expect(t, 400, "invalid_parent")
		l.newVersion(fid, []uuid.UUID{uuid.New()}, "x").Expect(t, 400, "invalid_parent")
	})

	t.Run("history", func(t *testing.T) {
		var all []dto.Version
		cursor := ""
		for {
			var p dto.VersionPage
			l.do("GET", "/files/"+fid+"/versions?limit=2&cursor="+cursor, nil).Want(t, 200).JSON(t, &p)
			all = append(all, p.Versions...)
			if p.NextCursor == nil {
				if len(p.Heads) != 1 {
					t.Errorf("heads = %v", p.Heads)
				}
				break
			}
			cursor = *p.NextCursor
		}
		if len(all) != 5 {
			t.Fatalf("got %d versions, want 5", len(all))
		}
		for i := 1; i < len(all); i++ {
			if all[i].Seq >= all[i-1].Seq {
				t.Errorf("versions not newest first: %d then %d", all[i-1].Seq, all[i].Seq)
			}
		}

		var v dto.Version
		l.do("GET", "/files/"+fid+"/versions/"+v1.String(), nil).Want(t, 200).JSON(t, &v)
		if len(v.ParentVersionIDs) != 0 {
			t.Errorf("first version has parents %v", v.ParentVersionIDs)
		}
		other := l.createFile(root, "third.txt", "t")
		l.do("GET", "/files/"+other.File.ID.String()+"/versions/"+v1.String(), nil).Expect(t, 404, "not_found")
	})

	t.Run("rename, move, delete, restore", func(t *testing.T) {
		dir := l.mkdir(root, "Box")
		var moved dto.FileMutation
		l.do("PATCH", "/files/"+fid, map[string]string{"parent_id": dir.Directory.ID.String(), "name": "n.txt"}).Want(t, 200).JSON(t, &moved)
		if moved.File.ParentID != dir.Directory.ID || moved.File.Name != "n.txt" || len(moved.File.Heads) != 1 {
			t.Errorf("moved = %+v", moved.File)
		}

		var del dto.FileMutation
		l.do("DELETE", "/files/"+fid, nil, ifMatch(moved.File.UpdatedSeq-1)).Expect(t, 412, "precondition_failed")
		l.do("DELETE", "/files/"+fid, nil, ifMatch(moved.File.UpdatedSeq)).Want(t, 200).JSON(t, &del)
		l.newVersion(fid, []uuid.UUID{v2}, "late").Expect(t, 409, "file_deleted")
		l.do("PATCH", "/files/"+fid, map[string]string{"name": "x"}).Expect(t, 409, "file_deleted")

		var restored dto.FileMutation
		l.do("POST", "/files/"+fid+"/restore", map[string]string{"parent_id": root}).Want(t, 200).JSON(t, &restored)
		if restored.File.DeletedAt != nil || restored.File.ParentID.String() != root {
			t.Errorf("restored = %+v", restored.File)
		}
	})
}

func TestSyncEndpoints(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "sync@example.com")
	root := l.u.RootID
	empty := merkle.EmptyDirHash.String()

	plan := func(cursor int64, hash string) dto.SyncPlan {
		t.Helper()
		var p dto.SyncPlan
		l.do("POST", "/sync/plan", map[string]any{"cursor_seq": cursor, "root_hash": hash}).Want(t, 200).JSON(t, &p)
		return p
	}
	if p := plan(0, empty); p.Mode != "up_to_date" || p.HeadSeq != 0 {
		t.Errorf("empty library plan = %+v", p)
	}

	docs := l.mkdir(root, "docs")
	f := l.createFile(docs.Directory.ID.String(), "a.txt", "a")
	l.mkdir(root, "zz")

	server := l.rootHash()
	for name, tc := range map[string]struct {
		cursor int64
		hash   string
		want   string
	}{
		"fresh client":            {0, empty, "events"},
		"same tree":               {1, server, "up_to_date"},
		"caught up but different": {3, empty, "merkle"},
		"ahead of the server":     {9, empty, "merkle"},
	} {
		if p := plan(tc.cursor, tc.hash); p.Mode != tc.want || p.HeadSeq != 3 || p.RootHash != server {
			t.Errorf("%s: plan = %+v, want mode %s", name, p, tc.want)
		}
	}

	t.Run("events", func(t *testing.T) {
		var p dto.EventPage
		l.do("GET", "/sync/events?after=0&limit=2", nil).Want(t, 200).JSON(t, &p)
		if len(p.Events) != 2 || !p.HasMore || p.HeadSeq != 3 || p.Events[0].Seq != 1 || p.Events[0].Type != "dir_created" {
			t.Errorf("first page = %+v", p)
		}
		if p.Events[0].DeviceID == nil || p.Events[0].DeviceID.String() != l.device {
			t.Errorf("event device = %v, want %s", p.Events[0].DeviceID, l.device)
		}
		l.do("GET", "/sync/events?after=2", nil).Want(t, 200).JSON(t, &p)
		if len(p.Events) != 1 || p.HasMore {
			t.Errorf("last page = %+v", p)
		}
		l.do("GET", "/sync/events", nil, invalid).Expect(t, 400, "invalid_request")
		l.do("GET", "/sync/events?after=0&limit=5000", nil, invalid).Expect(t, 400, "invalid_request")
	})

	t.Run("tree", func(t *testing.T) {
		var resp dto.TreeResponse
		l.do("POST", "/sync/tree", map[string]any{"directories": []map[string]string{{"id": root}, {"id": docs.Directory.ID.String()}}}).
			Want(t, 200).JSON(t, &resp)
		if resp.HeadSeq != 3 || len(resp.Directories) != 2 {
			t.Fatalf("tree = %+v", resp)
		}
		rootNode := resp.Directories[0]
		if rootNode.Hash != server || len(rootNode.Entries) != 2 {
			t.Errorf("root node = %+v", rootNode)
		}
		if a, b := rootNode.Entries[0].ID, rootNode.Entries[1].ID; strings.Compare(string(a[:]), string(b[:])) > 0 {
			t.Error("entries not ordered by id bytes")
		}
		docsNode := resp.Directories[1]
		if len(docsNode.Entries) != 1 || docsNode.Entries[0].ID != f.File.ID || len(docsNode.Entries[0].Heads) != 1 {
			t.Errorf("docs node = %+v", docsNode)
		}

		// The client-side check: rebuilding the root hash from entries matches.
		entries := make([]merkle.Entry, len(rootNode.Entries))
		for i, e := range rootNode.Entries {
			h, _ := merkle.ParseHash(e.Hash)
			kind := merkle.KindDirectory
			if e.Type == "file" {
				kind = merkle.KindFile
			}
			entries[i] = merkle.Entry{Kind: kind, ID: e.ID, Name: e.Name, Hash: h}
		}
		if got := merkle.DirHash(entries).String(); got != server {
			t.Errorf("root hash rebuilt from entries = %s, want %s", got, server)
		}

		l.do("DELETE", "/directories/"+docs.Directory.ID.String(), nil).Want(t, 200)
		l.do("POST", "/sync/tree", map[string]any{"directories": []map[string]string{{"id": docs.Directory.ID.String()}}}).
			Want(t, 200).JSON(t, &resp)
		if !resp.Directories[0].Deleted || len(resp.Directories[0].Entries) != 0 {
			t.Errorf("deleted node = %+v", resp.Directories[0])
		}
		l.do("POST", "/sync/tree", map[string]any{"directories": []map[string]string{{"id": uuid.NewString()}}}).Expect(t, 404, "not_found")
	})

	t.Run("pruned events", func(t *testing.T) {
		n, err := srv.Sync.PruneEvents(context.Background(), 1, -time.Hour)
		if err != nil || n == 0 {
			t.Fatalf("PruneEvents = %d, %v", n, err)
		}
		e := l.do("GET", "/sync/events?after=0", nil).Expect(t, 410, "cursor_expired")
		if e.Details["min_retained_seq"] == nil {
			t.Errorf("details = %v", e.Details)
		}
		p := plan(0, empty)
		if p.Mode != "merkle" || p.MinRetainedSeq != p.HeadSeq {
			t.Errorf("plan after pruning = %+v", p)
		}
		l.do("GET", "/sync/events?after="+jsonNum(p.MinRetainedSeq-1), nil).Want(t, 200)
	})
}

func TestLibraryAccess(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	alice := newLib(t, srv, "alice@example.com")
	bob := newLib(t, srv, "bob@example.com")
	mk := map[string]string{"id": uuid.NewString(), "parent_id": alice.u.RootID, "name": "x"}

	alice.do("POST", "/directories", mk, func(r *testutil.Request) { delete(r.Headers, "X-Device-ID"); r.Invalid = true }).
		Expect(t, 400, "missing_device_id")
	alice.do("POST", "/directories", mk, func(r *testutil.Request) { r.Headers["X-Device-ID"] = bob.device }).
		Expect(t, 403, "device_not_owned")

	// Bob can't see Alice's library at all...
	bobInAlice := &lib{t: t, srv: srv, u: alice.u, device: bob.device}
	bobInAlice.u.Access = bob.u.Access
	bobInAlice.do("GET", "/directories/"+alice.u.RootID, nil).Expect(t, 404, "not_found")

	// ...until he's a reader: then he can read and sync, but not write.
	if err := srv.DB.Exec(`INSERT INTO library_members (library_id, user_id, role) VALUES (?, ?, 'reader')`,
		alice.u.LibraryID, bob.u.ID).Error; err != nil {
		t.Fatal(err)
	}
	bobInAlice.do("GET", "/directories/"+alice.u.RootID, nil).Want(t, 200)
	bobInAlice.do("POST", "/sync/plan", map[string]any{"cursor_seq": 0, "root_hash": merkle.EmptyDirHash.String()}).Want(t, 200)
	bobInAlice.do("POST", "/directories", mk).Expect(t, 403, "forbidden")
}

func TestWatch(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t, func(d *router.Deps) { d.WatchPing = 50 * time.Millisecond })
	l := newLib(t, srv, "watch@example.com")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/v1/libraries/"+l.u.LibraryID+"/sync/watch", nil)
	req.Header.Set("Authorization", "Bearer "+l.u.Access)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); resp.StatusCode != 200 || ct != "text/event-stream" {
		t.Fatalf("status %d, content type %q", resp.StatusCode, ct)
	}

	lines := bufio.NewReader(resp.Body)
	sawPing := false
	nextHead := func() int64 {
		t.Helper()
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				t.Fatalf("reading stream: %v", err)
			}
			if strings.HasPrefix(line, ": ping") {
				sawPing = true
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				var msg struct {
					HeadSeq int64 `json:"head_seq"`
				}
				if err := json.Unmarshal([]byte(data), &msg); err != nil {
					t.Fatalf("bad data line %q", line)
				}
				return msg.HeadSeq
			}
		}
	}

	if h := nextHead(); h != 0 {
		t.Fatalf("initial head = %d, want 0", h)
	}
	time.Sleep(120 * time.Millisecond) // let a ping through
	l.mkdir(l.u.RootID, "a")
	if h := nextHead(); h != 1 {
		t.Fatalf("head after a write = %d, want 1", h)
	}
	if !sawPing {
		t.Error("no keep-alive ping")
	}
}
