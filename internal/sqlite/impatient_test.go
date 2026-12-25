package sqlite_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/sqlite"
)

func TestAnImpatientConnectionDoesNotWaitForAWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	writer, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	db := sqlite.OpenImpatient(path)
	defer func() { _ = db.Close() }()
	const count = `INSERT INTO sense_metrics (key, value) VALUES ('queries', 1) ON CONFLICT(key) DO UPDATE SET value = value + 1`
	if _, err := db.Exec(count); err != nil {
		t.Fatalf("with no other writer: %v", err)
	}
	if _, err := writer.DB().Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := db.Exec(count); !sqlite.IsBusy(err) {
		t.Errorf("err = %v, want busy", err)
	}
	if waited := time.Since(start); waited > time.Second {
		t.Errorf("waited %v", waited)
	}
}

// A session of the older version may write while a new one starts. The upgrade
// that it turns away must leave the index for the next try, version included.
func TestAnUpgradeTurnedAwayByAWriterIsTriedAgain(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the 5 s busy timeout")
	}
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	old, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Close() }()
	if _, err := old.DB().Exec(fmt.Sprintf("PRAGMA user_version = %d; BEGIN IMMEDIATE", sqlite.SchemaVersion-1)); err != nil {
		t.Fatal(err)
	}
	if a, err := sqlite.Open(ctx, path); !sqlite.IsBusy(err) {
		t.Fatalf("opened %v, err = %v, want busy", a, err)
	}
	if _, err := old.DB().Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	a, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	if !a.Rebuilt {
		t.Error("the older index passed for a current one")
	}
}
