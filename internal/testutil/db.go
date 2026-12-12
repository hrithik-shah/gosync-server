// Package testutil provides helpers for tests that need Postgres.
package testutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"gosync/internal/database"
)

const (
	// EnvDatabaseURL names a Postgres server tests may create databases on,
	// e.g. postgres://gosync:password@localhost:5432/syncdb?sslmode=disable.
	EnvDatabaseURL = "GOSYNC_TEST_DATABASE_URL"
	// EnvRequireDB makes tests fail, rather than skip, when EnvDatabaseURL
	// is unset. CI sets it so database tests can't be skipped by accident.
	EnvRequireDB = "GOSYNC_REQUIRE_TEST_DB"
)

var (
	adminOnce sync.Once
	adminDB   *gorm.DB
	adminURL  *url.URL
	adminErr  error
)

// NewDB returns a connection to a new, fully migrated database that is
// dropped when the test ends. Each test gets its own database, so tests
// can run in parallel and never see each other's rows.
func NewDB(t testing.TB) *gorm.DB {
	t.Helper()
	db, _ := NewDBWithURL(t)
	return db
}

// NewDBWithURL is NewDB, also returning the database's URL, for code
// that opens connections of its own (service.ListenHeads).
func NewDBWithURL(t testing.TB) (*gorm.DB, string) {
	t.Helper()
	raw := os.Getenv(EnvDatabaseURL)
	if raw == "" {
		if os.Getenv(EnvRequireDB) != "" {
			t.Fatalf("%s is set but %s is empty", EnvRequireDB, EnvDatabaseURL)
		}
		t.Skipf("%s not set; skipping database test", EnvDatabaseURL)
	}

	adminOnce.Do(func() {
		adminURL, adminErr = url.Parse(raw)
		if adminErr == nil {
			adminDB, adminErr = database.Open(context.Background(), raw)
		}
		if adminErr == nil {
			// CREATE/DROP DATABASE are slow by nature; don't log them.
			adminDB = adminDB.Session(&gorm.Session{Logger: adminDB.Logger.LogMode(logger.Silent)})
		}
	})
	if adminErr != nil {
		t.Fatalf("connecting to test server: %v", adminErr)
	}

	ctx := context.Background()
	name := "gosync_test_" + randomHex(8)
	if err := adminDB.WithContext(ctx).Exec(fmt.Sprintf(`CREATE DATABASE %q`, name)).Error; err != nil {
		t.Fatalf("creating test database: %v", err)
	}

	u := *adminURL
	u.Path = "/" + name
	db, err := database.Open(ctx, u.String())
	if err != nil {
		t.Fatalf("connecting to test database: %v", err)
	}
	t.Cleanup(func() {
		_ = database.Close(db)
		if err := adminDB.Exec(fmt.Sprintf(`DROP DATABASE IF EXISTS %q WITH (FORCE)`, name)).Error; err != nil {
			t.Errorf("dropping test database %s: %v", name, err)
		}
	})

	if err := database.Migrate(ctx, db); err != nil {
		t.Fatalf("migrating test database: %v", err)
	}
	return db, u.String()
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
