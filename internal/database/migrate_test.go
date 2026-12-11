package database_test

import (
	"context"
	"testing"

	"gosync/internal/database"
	"gosync/internal/testutil"
)

// Every migration's Down must undo its Up, so a rollback leaves a
// database the migrations can be applied to again.
func TestMigrationsRoundTrip(t *testing.T) {
	t.Parallel()
	db := testutil.NewDB(t) // already migrated up
	ctx := context.Background()

	p, err := database.NewMigrationProvider(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 0); err != nil {
		t.Fatalf("migrating down: %v", err)
	}

	var tables int64
	db.Raw(`SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name <> 'goose_db_version'`).Scan(&tables)
	if tables != 0 {
		t.Errorf("%d tables left after migrating down, want 0", tables)
	}

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("migrating up again: %v", err)
	}
}
