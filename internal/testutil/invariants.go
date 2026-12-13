package testutil

import (
	"testing"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/merkle"
)

// CheckInvariants fails the test if the library breaks one of the
// server's invariants:
//   - every live item's stored merkle_hash equals a from-scratch
//     recompute (PROTOCOL.md §5), and every live item's parent is live;
//   - every file's heads are exactly its DAG's sinks (versions nothing
//     was derived from), and there is at least one (PROTOCOL.md §2.1);
//   - stored events are numbered without gaps up to event_seq (§3.1);
//   - bytes_used is the total size of the library's distinct content,
//     and every version's content is still held by its library (§10);
//   - every file's size is its newest head's, and every live directory's
//     size and file_count total the live files below it (§17).
func CheckInvariants(t testing.TB, db *gorm.DB, libraryID uuid.UUID) {
	t.Helper()
	checkMerkle(t, db, libraryID)
	checkSizes(t, db, libraryID)
	checkHeads(t, db, libraryID)
	checkEventSeqs(t, db, libraryID)
	checkContent(t, db, libraryID)
	checkSquashes(t, db, libraryID)
}

// checkSizes recomputes PROTOCOL.md §17's sizes from scratch.
func checkSizes(t testing.TB, db *gorm.DB, libraryID uuid.UUID) {
	t.Helper()
	var bad []string
	must(t, db.Raw(`
		SELECT 'file ' || f.id || ': size ' || f.size || ', newest head ' || newest.size
		FROM files f JOIN LATERAL (
			SELECT v.size FROM file_heads h JOIN file_versions v ON v.id = h.version_id
			WHERE h.file_id = f.id ORDER BY v.seq DESC, v.id DESC LIMIT 1
		) newest ON true
		WHERE f.library_id = @lib AND f.size <> newest.size
		UNION ALL
		SELECT 'directory ' || d.id || ': ' || d.size || ' bytes in ' || d.file_count || ' files, recomputed ' ||
		       coalesce(t.size, 0) || ' in ' || coalesce(t.n, 0)
		FROM directories d LEFT JOIN (
			WITH RECURSIVE up AS (
				SELECT f.size, f.parent_id AS dir_id FROM files f WHERE f.library_id = @lib AND f.deleted_at IS NULL
				UNION ALL
				SELECT up.size, p.parent_id FROM up JOIN directories p ON p.id = up.dir_id WHERE p.parent_id IS NOT NULL
			)
			SELECT dir_id, sum(size) AS size, count(*) AS n FROM up GROUP BY dir_id
		) t ON t.dir_id = d.id
		WHERE d.library_id = @lib AND d.deleted_at IS NULL
		  AND (d.size <> coalesce(t.size, 0) OR d.file_count <> coalesce(t.n, 0))`,
		map[string]any{"lib": libraryID}).Scan(&bad).Error)
	if len(bad) > 0 {
		t.Errorf("size invariants broken: %v", bad)
	}
}

// checkSquashes checks PROTOCOL.md §13.5 and §13.2: no head and no
// stored parent is a squashed version, squashed versions have no chunks,
// and every other version's chunks tile its size exactly.
func checkSquashes(t testing.TB, db *gorm.DB, libraryID uuid.UUID) {
	t.Helper()
	var bad []string
	must(t, db.Raw(`
		SELECT 'head ' || h.version_id FROM file_heads h JOIN file_versions v ON v.id = h.version_id JOIN files f ON f.id = h.file_id
		WHERE f.library_id = @lib AND v.squashed_at IS NOT NULL
		UNION ALL
		SELECT 'parent ' || p.parent_id || ' of ' || p.version_id FROM file_version_parents p
		JOIN file_versions v ON v.id = p.parent_id JOIN files f ON f.id = v.file_id
		WHERE f.library_id = @lib AND v.squashed_at IS NOT NULL
		UNION ALL
		SELECT 'chunks of squashed ' || v.id FROM file_versions v JOIN files f ON f.id = v.file_id
		WHERE f.library_id = @lib AND v.squashed_at IS NOT NULL AND EXISTS (SELECT 1 FROM version_chunks c WHERE c.version_id = v.id)
		UNION ALL
		SELECT 'chunk offsets of ' || v.id FROM file_versions v JOIN files f ON f.id = v.file_id
		WHERE f.library_id = @lib AND v.squashed_at IS NULL AND EXISTS (SELECT 1 FROM version_chunks c WHERE c.version_id = v.id)
		  AND (v.size <> (SELECT sum(size) FROM version_chunks c WHERE c.version_id = v.id)
		       OR EXISTS (SELECT 1 FROM version_chunks c WHERE c.version_id = v.id
		                  AND c.start <> coalesce((SELECT sum(c2.size) FROM version_chunks c2 WHERE c2.version_id = v.id AND c2.idx < c.idx), 0)))`,
		map[string]any{"lib": libraryID}).Scan(&bad).Error)
	if len(bad) > 0 {
		t.Errorf("squash or chunk invariants broken: %v", bad)
	}
}

func checkContent(t testing.TB, db *gorm.DB, libraryID uuid.UUID) {
	t.Helper()
	var r struct {
		BytesUsed int64
		Held      int64
	}
	must(t, db.Raw(`
		SELECT l.bytes_used,
		       (SELECT coalesce(sum(b.size), 0) FROM library_blobs lb JOIN blobs b ON b.hash = lb.hash WHERE lb.library_id = l.id) AS held
		FROM libraries l WHERE l.id = ?`, libraryID).Scan(&r).Error)
	if r.BytesUsed != r.Held {
		t.Errorf("bytes_used = %d, but the library holds %d bytes of distinct content", r.BytesUsed, r.Held)
	}
	var orphaned []uuid.UUID
	must(t, db.Raw(`
		SELECT vc.version_id FROM version_chunks vc
		JOIN file_versions v ON v.id = vc.version_id JOIN files f ON f.id = v.file_id
		WHERE f.library_id = ? AND NOT EXISTS (
			SELECT 1 FROM library_blobs lb WHERE lb.library_id = f.library_id AND lb.hash = vc.chunk_hash)`, libraryID).
		Scan(&orphaned).Error)
	if len(orphaned) > 0 {
		t.Errorf("versions %v use content their library no longer holds", orphaned)
	}
}

type node struct {
	ID         uuid.UUID
	ParentID   *uuid.UUID
	Name       string
	MerkleHash string
}

func checkMerkle(t testing.TB, db *gorm.DB, libraryID uuid.UUID) {
	t.Helper()
	var dirs, files []node
	must(t, db.Raw(`SELECT id, parent_id, name, merkle_hash FROM directories WHERE library_id = ? AND deleted_at IS NULL`, libraryID).Scan(&dirs).Error)
	must(t, db.Raw(`SELECT id, parent_id, name, merkle_hash FROM files WHERE library_id = ? AND deleted_at IS NULL`, libraryID).Scan(&files).Error)
	var heads []struct {
		FileID      uuid.UUID
		VersionID   uuid.UUID
		ContentHash string
	}
	must(t, db.Raw(`
		SELECT h.file_id, h.version_id, v.content_hash
		FROM file_heads h JOIN file_versions v ON v.id = h.version_id JOIN files f ON f.id = h.file_id
		WHERE f.library_id = ?`, libraryID).Scan(&heads).Error)

	fileHeads := map[uuid.UUID][]merkle.Head{}
	for _, h := range heads {
		ch, err := merkle.ParseHash(h.ContentHash)
		must(t, err)
		fileHeads[h.FileID] = append(fileHeads[h.FileID], merkle.Head{VersionID: h.VersionID, ContentHash: ch})
	}

	live := map[uuid.UUID]bool{}
	children := map[uuid.UUID][]merkle.Entry{}
	var root *node
	for i, d := range dirs {
		live[d.ID] = true
		if d.ParentID == nil {
			root = &dirs[i]
		}
	}
	for _, f := range files {
		want := merkle.FileHash(fileHeads[f.ID]).String()
		if f.MerkleHash != want {
			t.Errorf("file %s (%q): stored hash %s, recomputed %s", f.ID, f.Name, f.MerkleHash, want)
		}
		if !live[*f.ParentID] {
			t.Errorf("live file %s (%q) is in a deleted or missing directory", f.ID, f.Name)
		}
		h, _ := merkle.ParseHash(want)
		children[*f.ParentID] = append(children[*f.ParentID], merkle.Entry{Kind: merkle.KindFile, ID: f.ID, Name: f.Name, Hash: h})
	}
	if root == nil {
		t.Fatal("library has no live root directory")
	}

	byParent := map[uuid.UUID][]node{}
	for _, d := range dirs {
		if d.ParentID != nil {
			if !live[*d.ParentID] {
				t.Errorf("live directory %s (%q) is in a deleted or missing directory", d.ID, d.Name)
			}
			byParent[*d.ParentID] = append(byParent[*d.ParentID], d)
		}
	}
	var hashOf func(d node) merkle.Hash
	hashOf = func(d node) merkle.Hash {
		entries := children[d.ID]
		for _, c := range byParent[d.ID] {
			entries = append(entries, merkle.Entry{Kind: merkle.KindDirectory, ID: c.ID, Name: c.Name, Hash: hashOf(c)})
		}
		h := merkle.DirHash(entries)
		if d.MerkleHash != h.String() {
			t.Errorf("directory %s (%q): stored hash %s, recomputed %s", d.ID, d.Name, d.MerkleHash, h)
		}
		return h
	}
	hashOf(*root)
}

func checkHeads(t testing.TB, db *gorm.DB, libraryID uuid.UUID) {
	t.Helper()
	var bad []struct {
		FileID uuid.UUID
		Heads  int
		Sinks  int
		Both   int
	}
	// For each file: its heads, its sinks, and how many are both. A
	// squashed version is a sink too (its replacement took its parents),
	// but it left the history and is never a head (PROTOCOL.md §13.5).
	must(t, db.Raw(`
		WITH sinks AS (
			SELECT v.file_id, v.id FROM file_versions v
			WHERE v.squashed_at IS NULL AND NOT EXISTS (SELECT 1 FROM file_version_parents p WHERE p.parent_id = v.id)
		)
		SELECT f.id AS file_id,
		       (SELECT count(*) FROM file_heads h WHERE h.file_id = f.id) AS heads,
		       (SELECT count(*) FROM sinks s WHERE s.file_id = f.id) AS sinks,
		       (SELECT count(*) FROM file_heads h JOIN sinks s ON s.id = h.version_id WHERE h.file_id = f.id) AS both
		FROM files f WHERE f.library_id = ?`, libraryID).Scan(&bad).Error)
	for _, b := range bad {
		if b.Heads == 0 || b.Heads != b.Sinks || b.Heads != b.Both {
			t.Errorf("file %s: %d heads, %d sinks, %d both; heads must equal the DAG's sinks", b.FileID, b.Heads, b.Sinks, b.Both)
		}
	}
}

func checkEventSeqs(t testing.TB, db *gorm.DB, libraryID uuid.UUID) {
	t.Helper()
	var r struct {
		EventSeq       int64
		MinRetainedSeq int64
		Count          int64
		MinSeq         *int64
		MaxSeq         *int64
	}
	must(t, db.Raw(`
		SELECT l.event_seq, l.min_retained_seq, count(e.seq) AS count, min(e.seq) AS min_seq, max(e.seq) AS max_seq
		FROM libraries l LEFT JOIN events e ON e.library_id = l.id
		WHERE l.id = ? GROUP BY l.id`, libraryID).Scan(&r).Error)
	if r.Count == 0 {
		return
	}
	if *r.MaxSeq != r.EventSeq || *r.MinSeq != r.MinRetainedSeq || r.Count != r.EventSeq-r.MinRetainedSeq+1 {
		t.Errorf("events: %d stored, seq %d..%d; library says %d..%d: gaps or drift",
			r.Count, *r.MinSeq, *r.MaxSeq, r.MinRetainedSeq, r.EventSeq)
	}
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
