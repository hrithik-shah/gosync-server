// Package testclient is a reference sync client. It follows
// api/PROTOCOL.md using only the HTTP API and keeps its tree in memory.
// Tests use it to check that clients converge; it is also the behavior
// the macOS and iOS clients should match.
package testclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"gosync/internal/api/dto"
	"gosync/internal/chunker"
	"gosync/internal/merkle"
)

type Dir struct {
	ID       uuid.UUID
	ParentID *uuid.UUID // nil for the root
	Name     string
}

type File struct {
	ID       uuid.UUID
	ParentID uuid.UUID
	Name     string
	Heads    []uuid.UUID // sorted; details in Client.versions
}

// Client is one device's view of one library.
type Client struct {
	BaseURL   string // server root, e.g. http://localhost:8080
	Token     string
	LibraryID uuid.UUID
	RootID    uuid.UUID
	DeviceID  uuid.UUID
	HTTP      *http.Client

	// Cursor is the last seq applied from the event stream (PROTOCOL.md §3.3).
	Cursor int64

	// SquashWindow: an edit within this long of this client's own
	// previous version of a file replaces it (PROTOCOL.md §13.5). 0 turns
	// squashing off.
	SquashWindow time.Duration
	// Parallel is how many chunks upload at once (PROTOCOL.md §13.2).
	Parallel int
	// WholeFiles uploads content as one piece with no chunk list, as a
	// Phase 2 client does.
	WholeFiles bool

	// Uploaded and Downloaded count content bytes sent and fetched.
	Uploaded   atomic.Int64
	Downloaded atomic.Int64

	dirs     map[uuid.UUID]*Dir
	files    map[uuid.UUID]*File
	versions map[uuid.UUID]dto.Version
	// mine records when this client created each of its versions, by its
	// own clock, for squashing.
	mine map[uuid.UUID]time.Time
	// chunks holds the content of every chunk this client has, by hash,
	// so downloads fetch only the rest.
	chunks map[string][]byte
}

// DefaultSquashWindow is the clients' default squash window.
const DefaultSquashWindow = 5 * time.Minute

func New(baseURL, token string, libraryID, rootID, deviceID uuid.UUID) *Client {
	return &Client{
		BaseURL: baseURL, Token: token, LibraryID: libraryID, RootID: rootID, DeviceID: deviceID,
		HTTP:         &http.Client{Timeout: 30 * time.Second},
		SquashWindow: DefaultSquashWindow,
		Parallel:     4,
		dirs:         map[uuid.UUID]*Dir{rootID: {ID: rootID}},
		files:        map[uuid.UUID]*File{},
		versions:     map[uuid.UUID]dto.Version{},
		mine:         map[uuid.UUID]time.Time{},
		chunks:       map[string][]byte{},
	}
}

// APIError is a non-2xx response.
type APIError struct {
	Status     int
	Code       string
	Body       string
	RetryAfter time.Duration // from Retry-After, on 429
}

func (e *APIError) Error() string { return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Body) }

// Code returns err's API error code, or "" if it isn't an API error.
func Code(err error) string {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func (c *Client) call(ctx context.Context, method, path string, body, out any) error {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}
	resp, err := c.send(ctx, method, path, "application/json", data)
	if err != nil {
		return err
	}
	if out != nil {
		return json.Unmarshal(resp, out)
	}
	return nil
}

// send makes a request under the library and returns the body of a 2xx
// response, or an *APIError.
func (c *Client) send(ctx context.Context, method, path, contentType string, body []byte) ([]byte, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+"/api/v1/libraries/"+c.LibraryID.String()+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("X-Device-ID", c.DeviceID.String())
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		var e struct{ Code string }
		_ = json.Unmarshal(data, &e)
		ae := &APIError{Status: resp.StatusCode, Code: e.Code, Body: string(data)}
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
			ae.RetryAfter = time.Duration(s) * time.Second
		}
		return nil, ae
	}
	return data, nil
}

// ── push: local changes, applied locally from the server's response ──

// newVersion uploads content's chunks the library lacks, several at a
// time, and returns a version body for it (PROTOCOL.md §13.2).
func (c *Client) newVersion(ctx context.Context, content string) (map[string]any, error) {
	data := []byte(content)
	h := sha256.Sum256(data)
	body := map[string]any{"id": uuid.New(), "size": len(data), "content_hash": hex.EncodeToString(h[:]), "mtime": time.Now().UTC()}
	refs := chunker.Split(data)
	if c.WholeFiles {
		refs = nil
	}
	if len(refs) == 0 {
		// Empty content, or a whole-file upload: one chunk, the whole
		// file, sent without a chunk list.
		refs = []chunker.Ref{{Hash: h, Size: int64(len(data))}}
	} else {
		list := make([]map[string]any, len(refs))
		for i, r := range refs {
			list[i] = map[string]any{"hash": hex.EncodeToString(r.Hash[:]), "size": r.Size}
		}
		body["chunks"] = list
	}

	hashes := make([]string, 0, len(refs))
	byHash := map[string]chunker.Ref{}
	for _, r := range refs {
		hx := hex.EncodeToString(r.Hash[:])
		if _, dup := byHash[hx]; !dup {
			hashes = append(hashes, hx)
			byHash[hx] = r
		}
		c.chunks[hx] = data[r.Offset : r.Offset+r.Size]
	}
	var missing []string
	for batch := range slices.Chunk(hashes, 1000) {
		var out struct{ Missing []string }
		if err := c.call(ctx, "POST", "/blobs/missing", map[string]any{"hashes": batch}, &out); err != nil {
			return nil, err
		}
		missing = append(missing, out.Missing...)
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(max(1, c.Parallel))
	for _, hx := range missing {
		r := byHash[hx]
		g.Go(func() error {
			if _, err := c.send(gctx, "PUT", "/blobs/"+hx, "application/octet-stream", data[r.Offset:r.Offset+r.Size]); err != nil {
				return err
			}
			c.Uploaded.Add(r.Size)
			return nil
		})
	}
	return body, g.Wait()
}

// Download returns a version's content: it reads the version's chunk
// list, fetches the chunks it doesn't have, and checks every chunk and
// the whole against their hashes (PROTOCOL.md §13.2, §13.4).
func (c *Client) Download(ctx context.Context, fileID, versionID uuid.UUID) ([]byte, error) {
	var list dto.VersionChunks
	if err := c.call(ctx, "GET", "/files/"+fileID.String()+"/versions/"+versionID.String()+"/chunks", nil, &list); err != nil {
		return nil, err
	}
	var need []dto.VersionChunk
	queued := map[string]bool{}
	for _, ch := range list.Chunks {
		if _, ok := c.chunks[ch.Hash]; !ok && !queued[ch.Hash] {
			queued[ch.Hash] = true
			need = append(need, ch)
		}
	}
	var mu sync.Mutex
	fetched := map[string][]byte{}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(max(1, c.Parallel))
	for _, ch := range need {
		g.Go(func() error {
			b, err := c.send(gctx, "GET", "/blobs/"+ch.Hash, "", nil)
			if err != nil {
				return err
			}
			if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != ch.Hash {
				return fmt.Errorf("chunk %s hashes to %x", ch.Hash, sum)
			}
			c.Downloaded.Add(int64(len(b)))
			mu.Lock()
			fetched[ch.Hash] = b
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	for h, b := range fetched {
		c.chunks[h] = b
	}
	var data []byte
	for _, ch := range list.Chunks {
		data = append(data, c.chunks[ch.Hash]...)
	}
	h := sha256.Sum256(data)
	if want := c.versions[versionID].ContentHash; want != "" && hex.EncodeToString(h[:]) != want {
		return nil, fmt.Errorf("downloaded content of version %s hashes to %x, want %s", versionID, h, want)
	}
	return data, nil
}

func (c *Client) Mkdir(ctx context.Context, parent uuid.UUID, name string) (uuid.UUID, error) {
	var out dto.DirectoryMutation
	id := uuid.New()
	err := c.call(ctx, "POST", "/directories", map[string]any{"id": id, "parent_id": parent, "name": name}, &out)
	if err == nil {
		c.applyDirectory(out.Directory)
	}
	return id, err
}

func (c *Client) CreateFile(ctx context.Context, parent uuid.UUID, name, content string) (uuid.UUID, error) {
	var out dto.FileMutation
	id := uuid.New()
	version, err := c.newVersion(ctx, content)
	if err != nil {
		return id, err
	}
	err = c.call(ctx, "POST", "/files", map[string]any{"id": id, "parent_id": parent, "name": name, "version": version}, &out)
	if err == nil {
		c.applyFile(out.File)
		c.mine[out.File.Heads[0].ID] = time.Now()
	}
	return id, err
}

// Edit uploads new content based on every head this client knows, so
// editing a conflicted file merges it (PROTOCOL.md §2.3).
func (c *Client) Edit(ctx context.Context, fileID uuid.UUID, content string) error {
	f, ok := c.files[fileID]
	if !ok {
		return fmt.Errorf("edit: unknown file %s", fileID)
	}
	body, err := c.newVersion(ctx, content)
	if err != nil {
		return err
	}
	body["parent_version_ids"] = f.Heads
	// Squash an edit made soon after this client's own previous version.
	if len(f.Heads) == 1 && c.SquashWindow > 0 {
		if at, ok := c.mine[f.Heads[0]]; ok && time.Since(at) < c.SquashWindow {
			body["squash"] = true
		}
	}
	var out dto.VersionMutation
	for {
		err = c.call(ctx, "POST", "/files/"+fileID.String()+"/versions", body, &out)
		var ae *APIError
		if !errors.As(err, &ae) || ae.Code != "rate_limited" {
			break
		}
		// Too soon after the previous version (§13.6): wait, then retry
		// the same request.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(max(ae.RetryAfter, 100*time.Millisecond)):
		}
	}
	if err == nil {
		c.applyFile(out.File)
		c.mine[out.Version.ID] = time.Now()
		if out.SquashedVersionID != nil {
			c.forget(*out.SquashedVersionID)
		}
	}
	return err
}

// forget drops a squashed version (§13.5).
func (c *Client) forget(id uuid.UUID) {
	delete(c.versions, id)
	delete(c.mine, id)
}

// Update renames and/or moves a file or directory.
func (c *Client) Update(ctx context.Context, id uuid.UUID, name *string, parent *uuid.UUID) error {
	body := map[string]any{}
	if name != nil {
		body["name"] = *name
	}
	if parent != nil {
		body["parent_id"] = *parent
	}
	if _, isDir := c.dirs[id]; isDir {
		var out dto.DirectoryMutation
		err := c.call(ctx, "PATCH", "/directories/"+id.String(), body, &out)
		if err == nil {
			c.applyDirectory(out.Directory)
		}
		return err
	}
	var out dto.FileMutation
	err := c.call(ctx, "PATCH", "/files/"+id.String(), body, &out)
	if err == nil {
		c.applyFile(out.File)
	}
	return err
}

func (c *Client) Delete(ctx context.Context, id uuid.UUID) error {
	if _, isDir := c.dirs[id]; isDir {
		var out dto.DirectoryMutation
		err := c.call(ctx, "DELETE", "/directories/"+id.String(), nil, &out)
		if err == nil {
			c.applyDirectory(out.Directory)
		}
		return err
	}
	var out dto.FileMutation
	err := c.call(ctx, "DELETE", "/files/"+id.String(), nil, &out)
	if err == nil {
		c.applyFile(out.File)
	}
	return err
}

func (c *Client) applyDirectory(d dto.Directory) {
	if d.DeletedAt != nil {
		c.removeSubtree(d.ID)
		return
	}
	c.dirs[d.ID] = &Dir{ID: d.ID, ParentID: d.ParentID, Name: d.Name}
}

func (c *Client) applyFile(f dto.File) {
	if f.DeletedAt != nil {
		delete(c.files, f.ID)
		return
	}
	c.files[f.ID] = &File{ID: f.ID, ParentID: f.ParentID, Name: f.Name, Heads: c.learn(f.Heads)}
}

// learn records versions and returns their sorted IDs.
func (c *Client) learn(vs []dto.Version) []uuid.UUID {
	ids := make([]uuid.UUID, len(vs))
	for i, v := range vs {
		c.versions[v.ID] = v
		ids[i] = v.ID
	}
	sortIDs(ids)
	return ids
}

// removeSubtree removes a directory and everything below it, found by
// parent pointers, so it also works if the directory itself is already
// gone locally.
func (c *Client) removeSubtree(id uuid.UUID) {
	gone := map[uuid.UUID]bool{id: true}
	for grew := true; grew; {
		grew = false
		for _, d := range c.dirs {
			if d.ParentID != nil && gone[*d.ParentID] && !gone[d.ID] {
				gone[d.ID], grew = true, true
			}
		}
	}
	for d := range gone {
		delete(c.dirs, d)
	}
	for _, f := range c.files {
		if gone[f.ParentID] {
			delete(c.files, f.ID)
		}
	}
}

// ── pull ──

// Sync brings the client up to date (PROTOCOL.md §4) and returns the
// mode the server chose.
func (c *Client) Sync(ctx context.Context) (string, error) {
	var plan dto.SyncPlan
	if err := c.call(ctx, "POST", "/sync/plan", map[string]any{"cursor_seq": c.Cursor, "root_hash": c.RootHash().String()}, &plan); err != nil {
		return "", err
	}
	switch plan.Mode {
	case "up_to_date":
		c.Cursor = plan.HeadSeq
		return plan.Mode, nil
	case "events":
		err := c.pullEvents(ctx)
		if Code(err) == "cursor_expired" {
			return "merkle", c.merkleSync(ctx)
		}
		return plan.Mode, err
	default:
		return plan.Mode, c.merkleSync(ctx)
	}
}

// pullEvents applies every event after the cursor (§4.2).
func (c *Client) pullEvents(ctx context.Context) error {
	for {
		var page dto.EventPage
		if err := c.call(ctx, "GET", fmt.Sprintf("/sync/events?after=%d&limit=50", c.Cursor), nil, &page); err != nil {
			return err
		}
		for _, ev := range page.Events {
			if err := c.apply(ctx, ev); err != nil {
				return fmt.Errorf("applying event %d (%s): %w", ev.Seq, ev.Type, err)
			}
			c.Cursor = ev.Seq
		}
		if !page.HasMore {
			return nil
		}
	}
}

// apply applies one event idempotently (§3.2). The client's own events
// are applied too: the protocol allows skipping them, and applying them
// is simpler and harmless.
func (c *Client) apply(ctx context.Context, ev dto.Event) error {
	switch ev.Type {
	case "dir_created":
		var p dto.DirCreatedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return err
		}
		if _, ok := c.dirs[p.DirID]; !ok {
			c.dirs[p.DirID] = &Dir{ID: p.DirID, ParentID: &p.ParentID, Name: p.Name}
		}
	case "dir_renamed":
		var p dto.DirRenamedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return err
		}
		if d, ok := c.dirs[p.DirID]; ok {
			d.Name = p.NewName
		}
	case "dir_moved":
		var p dto.DirMovedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return err
		}
		if d, ok := c.dirs[p.DirID]; ok {
			d.ParentID = &p.NewParentID
		}
	case "dir_deleted":
		var p dto.DirDeletedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return err
		}
		c.removeSubtree(p.DirID)
	case "dir_restored":
		var p dto.DirRestoredPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return err
		}
		c.dirs[p.DirID] = &Dir{ID: p.DirID, ParentID: &p.ParentID, Name: p.Name}
		// The subtree isn't in the event: fetch it.
		return c.walk(ctx, p.DirID)
	case "file_created":
		var p dto.FileCreatedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return err
		}
		if _, ok := c.files[p.FileID]; !ok {
			c.files[p.FileID] = &File{ID: p.FileID, ParentID: p.ParentID, Name: p.Name, Heads: c.learn([]dto.Version{p.Version})}
		}
	case "file_renamed":
		var p dto.FileRenamedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return err
		}
		if f, ok := c.files[p.FileID]; ok {
			f.Name = p.NewName
		}
	case "file_moved":
		var p dto.FileMovedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return err
		}
		if f, ok := c.files[p.FileID]; ok {
			f.ParentID = p.NewParentID
		}
	case "file_deleted":
		var p dto.FileDeletedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return err
		}
		delete(c.files, p.FileID)
	case "file_restored":
		var p dto.FileRestoredPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return err
		}
		c.files[p.FileID] = &File{ID: p.FileID, ParentID: p.ParentID, Name: p.Name, Heads: c.learn(p.Heads)}
	case "version_created":
		var p dto.VersionCreatedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return err
		}
		c.versions[p.Version.ID] = p.Version
		if f, ok := c.files[p.FileID]; ok {
			heads := slices.Clone(p.Heads)
			sortIDs(heads)
			f.Heads = heads
		}
		if p.SquashedVersionID != nil {
			c.forget(*p.SquashedVersionID)
		}
	default:
		// Unknown types are skipped (§3.2).
	}
	return nil
}

// merkleSync is §4.3: walk the tree from the root, descending only where
// hashes differ, then replay the events written during the walk.
func (c *Client) merkleSync(ctx context.Context) error {
	var plan dto.SyncPlan
	if err := c.call(ctx, "POST", "/sync/plan", map[string]any{"cursor_seq": c.Cursor, "root_hash": c.RootHash().String()}, &plan); err != nil {
		return err
	}
	s0 := plan.HeadSeq
	if err := c.walk(ctx, c.RootID); err != nil {
		return err
	}
	c.Cursor = s0
	return c.pullEvents(ctx)
}

// walk reconciles the subtree at start with the server's.
func (c *Client) walk(ctx context.Context, start uuid.UUID) error {
	type pending struct {
		id     uuid.UUID
		cursor string
	}
	queue := []pending{{id: start}}
	serverKids := map[uuid.UUID]map[uuid.UUID]bool{} // per inspected directory, across pages
	var deletedNodes []uuid.UUID

	for len(queue) > 0 {
		batch := queue[:min(len(queue), 100)]
		queue = queue[len(batch):]
		reqs := make([]map[string]any, len(batch))
		for i, p := range batch {
			reqs[i] = map[string]any{"id": p.id}
			if p.cursor != "" {
				reqs[i]["entries_cursor"] = p.cursor
			}
		}
		var resp dto.TreeResponse
		if err := c.call(ctx, "POST", "/sync/tree", map[string]any{"directories": reqs}, &resp); err != nil {
			return err
		}
		for i, node := range resp.Directories {
			if node.Deleted {
				deletedNodes = append(deletedNodes, node.ID)
				continue
			}
			firstPage := batch[i].cursor == ""
			if firstPage && node.NextEntriesCursor == nil && node.Hash == c.dirHash(node.ID).String() {
				continue // identical subtree
			}
			if serverKids[node.ID] == nil {
				serverKids[node.ID] = map[uuid.UUID]bool{}
			}
			for _, e := range node.Entries {
				serverKids[node.ID][e.ID] = true
				parent := node.ID
				if e.Type == "directory" {
					d, ok := c.dirs[e.ID]
					if !ok {
						d = &Dir{ID: e.ID}
						c.dirs[e.ID] = d
					}
					d.ParentID, d.Name = &parent, e.Name // matched by ID: a move is a parent change
					if c.dirHash(e.ID).String() != e.Hash {
						queue = append(queue, pending{id: e.ID})
					}
				} else {
					c.files[e.ID] = &File{ID: e.ID, ParentID: parent, Name: e.Name, Heads: c.learn(e.Heads)}
				}
			}
			if node.NextEntriesCursor != nil {
				queue = append(queue, pending{id: node.ID, cursor: *node.NextEntriesCursor})
			}
		}
	}

	// Deletes wait until the walk is done: an item missing from one
	// directory may have turned up under another.
	for dirID, kids := range serverKids {
		for _, d := range c.dirs {
			if d.ParentID != nil && *d.ParentID == dirID && !kids[d.ID] {
				c.removeSubtree(d.ID)
			}
		}
		for _, f := range c.files {
			if f.ParentID == dirID && !kids[f.ID] {
				delete(c.files, f.ID)
			}
		}
	}
	for _, id := range deletedNodes {
		c.removeSubtree(id)
	}
	return nil
}

// ── local state ──

// RootHash is the library's Merkle root computed from local state.
func (c *Client) RootHash() merkle.Hash { return c.dirHash(c.RootID) }

func (c *Client) dirHash(id uuid.UUID) merkle.Hash {
	return c.dirHashGuarded(id, map[uuid.UUID]bool{})
}

func (c *Client) dirHashGuarded(id uuid.UUID, onPath map[uuid.UUID]bool) merkle.Hash {
	if onPath[id] {
		panic(fmt.Sprintf("testclient: directory cycle through %s", id))
	}
	onPath[id] = true
	defer delete(onPath, id)

	var entries []merkle.Entry
	for _, d := range c.dirs {
		if d.ParentID != nil && *d.ParentID == id {
			entries = append(entries, merkle.Entry{Kind: merkle.KindDirectory, ID: d.ID, Name: d.Name, Hash: c.dirHashGuarded(d.ID, onPath)})
		}
	}
	for _, f := range c.files {
		if f.ParentID == id {
			entries = append(entries, merkle.Entry{Kind: merkle.KindFile, ID: f.ID, Name: f.Name, Hash: c.fileHash(f)})
		}
	}
	return merkle.DirHash(entries)
}

func (c *Client) fileHash(f *File) merkle.Hash {
	heads := make([]merkle.Head, len(f.Heads))
	for i, id := range f.Heads {
		h, _ := merkle.ParseHash(c.versions[id].ContentHash)
		heads[i] = merkle.Head{VersionID: id, ContentHash: h}
	}
	return merkle.FileHash(heads)
}

// Snapshot lists the tree reachable from the root, one line per item,
// sorted by path: for readable diffs when two clients disagree.
func (c *Client) Snapshot() string {
	var lines []string
	var visit func(id uuid.UUID, path string)
	visit = func(id uuid.UUID, path string) {
		for _, d := range c.dirs {
			if d.ParentID != nil && *d.ParentID == id {
				p := path + "/" + d.Name
				lines = append(lines, fmt.Sprintf("%s/ %s", p, d.ID))
				visit(d.ID, p)
			}
		}
		for _, f := range c.files {
			if f.ParentID == id {
				lines = append(lines, fmt.Sprintf("%s/%s %s heads=%v", path, f.Name, f.ID, f.Heads))
			}
		}
	}
	visit(c.RootID, "")
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// Find returns the ID of the live item at a slash-separated path.
func (c *Client) Find(path string) (uuid.UUID, bool) {
	cur := c.RootID
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, name := range parts {
		found := false
		for _, d := range c.dirs {
			if d.ParentID != nil && *d.ParentID == cur && d.Name == name {
				cur, found = d.ID, true
				break
			}
		}
		if !found && i == len(parts)-1 {
			for _, f := range c.files {
				if f.ParentID == cur && f.Name == name {
					return f.ID, true
				}
			}
		}
		if !found {
			return uuid.Nil, false
		}
	}
	return cur, true
}

// Heads returns a file's head version IDs.
func (c *Client) Heads(fileID uuid.UUID) []uuid.UUID {
	if f, ok := c.files[fileID]; ok {
		return slices.Clone(f.Heads)
	}
	return nil
}

// Items returns the IDs of every live directory (except the root) and
// file the client knows.
func (c *Client) Items() (dirs, files []uuid.UUID) {
	for id := range c.dirs {
		if id != c.RootID {
			dirs = append(dirs, id)
		}
	}
	for id := range c.files {
		files = append(files, id)
	}
	sortIDs(dirs)
	sortIDs(files)
	return dirs, files
}

func sortIDs(ids []uuid.UUID) {
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
}
