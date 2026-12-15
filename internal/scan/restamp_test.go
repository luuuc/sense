package scan_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/ignore"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/sqlite"
)

// staleRows counts indexed files whose on-disk mtime is newer than their
// indexed_at: the same rule `sense status` and the drift checks apply.
func staleRows(t *testing.T, root string) int {
	t.Helper()
	ctx := context.Background()
	a, err := sqlite.Open(ctx, filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatalf("open index: %v", err)
	}
	defer func() { _ = a.Close() }()

	rows, err := a.DB().QueryContext(ctx, `SELECT path, indexed_at FROM sense_files`)
	if err != nil {
		t.Fatalf("query files: %v", err)
	}
	defer func() { _ = rows.Close() }()

	var stale int
	for rows.Next() {
		var path, at string
		if err := rows.Scan(&path, &at); err != nil {
			t.Fatalf("scan row: %v", err)
		}
		indexedAt, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			t.Fatalf("parse indexed_at %q: %v", at, err)
		}
		info, err := os.Stat(filepath.Join(root, path))
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if info.ModTime().After(indexedAt) {
			stale++
		}
	}
	return stale
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	writeFile(t, dst, string(data))
}

// A copied index in a fresh checkout (a new git worktree) sees every file
// with a newer mtime but the same content. One scan must clear that drift
// without re-parsing anything (issue #355).
func TestScanClearsStaleCopiedIndexInFreshCheckout(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "a.go"), "package a\n\nfunc Hello() {}\n")
	writeFile(t, filepath.Join(src, "b.go"), "package a\n\nfunc World() {}\n")
	if _, err := scan.Run(ctx, quietOpts(src)); err != nil {
		t.Fatalf("seed scan: %v", err)
	}

	dst := t.TempDir()
	copyFile(t, filepath.Join(src, ".sense", "index.db"), filepath.Join(dst, ".sense", "index.db"))
	later := time.Now().Add(time.Second)
	for _, f := range []string{"a.go", "b.go"} {
		copyFile(t, filepath.Join(src, f), filepath.Join(dst, f))
		if err := os.Chtimes(filepath.Join(dst, f), later, later); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
	}
	if got := staleRows(t, dst); got != 2 {
		t.Fatalf("stale before scan = %d, want 2", got)
	}

	// The scan starts after the checkout's files were written.
	time.Sleep(time.Until(later) + 10*time.Millisecond)
	res, err := scan.Run(ctx, quietOpts(dst))
	if err != nil {
		t.Fatalf("scan copy: %v", err)
	}
	if res.Changed != 0 {
		t.Errorf("Changed = %d, want 0 (content is identical)", res.Changed)
	}
	if got := staleRows(t, dst); got != 0 {
		t.Errorf("stale after scan = %d, want 0", got)
	}
}

// The incremental path (session-start catch-up, watcher) skips an
// unchanged file the same way, and must also clear its drift.
func TestRunIncrementalClearsStaleUnchangedFile(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.go"), "package a\n\nfunc Hello() {}\n")
	if _, err := scan.Run(ctx, quietOpts(root)); err != nil {
		t.Fatalf("initial scan: %v", err)
	}

	adapter, err := sqlite.Open(ctx, filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatalf("open adapter: %v", err)
	}
	defer func() { _ = adapter.Close() }()
	if _, err := adapter.DB().ExecContext(ctx,
		`UPDATE sense_files SET indexed_at = '2000-01-01T00:00:00Z'`); err != nil {
		t.Fatalf("age indexed_at: %v", err)
	}
	if got := staleRows(t, root); got != 1 {
		t.Fatalf("stale before = %d, want 1", got)
	}

	matcher, err := ignore.Build(root, nil)
	if err != nil {
		t.Fatalf("build matcher: %v", err)
	}
	res, err := scan.RunIncremental(ctx, scan.IncrementalOptions{
		Root:          root,
		Idx:           adapter,
		Matcher:       matcher,
		MaxFileSizeKB: 512,
		Output:        io.Discard,
		Warnings:      &bytes.Buffer{},
		Changed:       []string{"a.go"},
	})
	if err != nil {
		t.Fatalf("RunIncremental: %v", err)
	}
	if res.Changed != 0 {
		t.Errorf("Changed = %d, want 0 (content is identical)", res.Changed)
	}
	if got := staleRows(t, root); got != 0 {
		t.Errorf("stale after = %d, want 0", got)
	}
}
