package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/sqlite"
)

// TestComputeFreshnessUnparseableLastScan covers the guard where the index's
// MAX(indexed_at) is present but not a valid timestamp: computeFreshness
// cannot report an age it cannot parse, so it returns nil.
func TestComputeFreshnessUnparseableLastScan(t *testing.T) {
	dir := t.TempDir()
	senseDir := filepath.Join(dir, ".sense")
	if err := os.MkdirAll(senseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	adapter, err := sqlite.Open(ctx, filepath.Join(senseDir, "bad_scan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adapter.Close() }()

	if _, err := adapter.DB().ExecContext(ctx,
		`INSERT INTO sense_files (path, language, hash, symbols, indexed_at)
		 VALUES ('only.go','go','h',0,'garbage-scan-time')`); err != nil {
		t.Fatal(err)
	}

	f := computeFreshness(ctx, adapter.DB(), nil)
	if f != nil {
		t.Errorf("expected nil freshness when last_scan is unparseable, got %+v", f)
	}
}
