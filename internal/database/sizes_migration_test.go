package database_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"gosync/internal/database"
	"gosync/internal/testutil"
)

// Migration 00008 backfills folder sizes (PROTOCOL.md §17) from the data
// already there: newest heads, live subtrees, and tombstones deleted with
// their folder.
func TestFolderSizesBackfill(t *testing.T) {
	t.Parallel()
	db := testutil.NewDB(t)
	ctx := context.Background()
	p, err := database.NewMigrationProvider(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 7); err != nil {
		t.Fatalf("migrating down to 7: %v", err)
	}

	hash := strings.Repeat("0", 64)
	lib, user := uuid.New(), uuid.New()
	ids := map[string]uuid.UUID{}
	id := func(name string) uuid.UUID {
		if _, ok := ids[name]; !ok {
			ids[name] = uuid.New()
		}
		return ids[name]
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if err := db.Exec(q, args...).Error; err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO users (id, name, email, password_hash) VALUES (?, 'U', 'u@example.com', 'x')`, user)
	exec(`INSERT INTO libraries (id, name, event_seq) VALUES (?, 'L', 20)`, lib)
	// dir adds a directory; names are keys, and the root is "root".
	dir := func(name, parent string, deletedSeq *int64) {
		var parentID *uuid.UUID
		stored := name
		if name == "root" {
			stored = ""
		} else {
			p := id(parent)
			parentID = &p
		}
		exec(`INSERT INTO directories (id, library_id, parent_id, name, merkle_hash, deleted_at, deleted_seq)
			VALUES (?, ?, ?, ?, ?, CASE WHEN ?::bigint IS NULL THEN NULL ELSE now() END, ?)`,
			id(name), lib, parentID, stored, hash, deletedSeq, deletedSeq)
	}
	// file adds a file with one head per size, the last the newest.
	file := func(name, parent string, deletedSeq *int64, sizes ...int64) {
		exec(`INSERT INTO files (id, library_id, parent_id, name, merkle_hash, deleted_at, deleted_seq)
			VALUES (?, ?, ?, ?, ?, CASE WHEN ?::bigint IS NULL THEN NULL ELSE now() END, ?)`,
			id(name), lib, id(parent), name, hash, deletedSeq, deletedSeq)
		for i, size := range sizes {
			v := uuid.New()
			exec(`INSERT INTO file_versions (id, file_id, size, content_hash, mtime, seq) VALUES (?, ?, ?, ?, now(), ?)`,
				v, id(name), size, hash, i+1)
			exec(`INSERT INTO file_heads (file_id, version_id) VALUES (?, ?)`, id(name), v)
		}
	}
	seq := func(n int64) *int64 { return &n }

	dir("root", "", nil)
	dir("A", "root", nil)
	dir("B", "A", nil)
	dir("C", "root", seq(8)) // deleted with everything in it
	dir("D", "C", seq(8))

	// An older version that is no longer a head doesn't count.
	file("a1", "A", nil, 10)
	exec(`INSERT INTO file_versions (id, file_id, size, content_hash, mtime, seq) VALUES (?, ?, 5, ?, now(), 0)`, uuid.New(), id("a1"), hash)
	file("b1", "B", nil, 100)
	file("b2", "B", seq(7), 1000) // deleted on its own
	file("conflict", "root", nil, 20, 30)
	file("c1", "C", seq(8), 7)
	file("d1", "D", seq(8), 3)
	file("d0", "D", seq(5), 50) // deleted before its folder

	if _, err := p.UpTo(ctx, 8); err != nil {
		t.Fatalf("migrating up to 8: %v", err)
	}

	for name, want := range map[string]int64{"a1": 10, "b1": 100, "b2": 1000, "conflict": 30, "c1": 7} {
		var got int64
		db.Raw(`SELECT size FROM files WHERE id = ?`, id(name)).Scan(&got)
		if got != want {
			t.Errorf("file %s: size %d, want %d", name, got, want)
		}
	}
	for name, want := range map[string][2]int64{
		"root": {140, 3}, // a1 + b1 + conflict
		"A":    {110, 2},
		"B":    {100, 1},
		"C":    {10, 2}, // its tombstone keeps c1 and d1
		"D":    {3, 1},
	} {
		var got struct{ Size, FileCount int64 }
		db.Raw(`SELECT size, file_count FROM directories WHERE id = ?`, id(name)).Scan(&got)
		if got.Size != want[0] || got.FileCount != want[1] {
			t.Errorf("directory %s: %d bytes in %d files, want %d in %d", name, got.Size, got.FileCount, want[0], want[1])
		}
	}
}
