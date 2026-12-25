package sqlite_test

import (
	"context"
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
	db, err := sqlite.OpenImpatient(path)
	if err != nil {
		t.Fatal(err)
	}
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
