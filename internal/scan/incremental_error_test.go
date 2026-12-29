package scan_test

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/ignore"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/scan/scantest"
	"github.com/luuuc/sense/internal/sqlite"
)

// TestRunIncremental_PrepareStmtError covers RunIncremental's first failure
// guard: preparing the per-symbol statement fails on a closed index, so the
// run aborts with a wrapped error before any file is processed.
func TestRunIncremental_PrepareStmtError(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.go"), "package a\n\nfunc Hello() {}\n")

	ctx := context.Background()
	if _, err := scan.Run(ctx, quietOpts(root)); err != nil {
		t.Fatalf("initial scan: %v", err)
	}

	dbPath := filepath.Join(root, ".sense", "index.db")
	adapter, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open adapter: %v", err)
	}
	_ = adapter.Close() // close so PrepareSymbolStmt fails

	matcher, err := ignore.Build(root, nil)
	if err != nil {
		t.Fatalf("build matcher: %v", err)
	}

	_, err = scan.RunIncremental(ctx, scan.IncrementalOptions{
		Root:          root,
		Idx:           adapter,
		Matcher:       matcher,
		MaxFileSizeKB: 512,
		Output:        io.Discard,
		Warnings:      io.Discard,
		Changed:       []string{"a.go"},
	})
	if err == nil {
		t.Fatal("expected error preparing symbol stmt on a closed index")
	}
}

// errOnly is a context that reports cancellation when asked and never signals
// it: the index, which waits on Done, keeps answering, and the update, which
// asks Err once the files are parsed, stops there.
type errOnly struct{ context.Context }

func (errOnly) Err() error { return context.Canceled }

// An update cancelled while it parses stops before it writes anything.
func TestRunIncrementalStopsAfterParsingWhenCancelled(t *testing.T) {
	t.Parallel()
	repo := scantest.NewRepo(t, map[string]string{"a.go": "package a\n\nfunc Hello() {}\n"})
	_, adapter := repo.Scan(scan.Options{})
	defer func() { _ = adapter.Close() }()
	writeFile(t, filepath.Join(repo.Root, "a.go"), "package a\n\nfunc Hello() {}\n\nfunc Added() {}\n")
	matcher, err := ignore.Build(repo.Root, nil)
	if err != nil {
		t.Fatal(err)
	}

	_, err = scan.RunIncremental(errOnly{context.Background()}, scan.IncrementalOptions{
		Root:          repo.Root,
		Idx:           adapter,
		Matcher:       matcher,
		MaxFileSizeKB: 512,
		Output:        io.Discard,
		Warnings:      io.Discard,
		Changed:       []string{"a.go"},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the cancellation", err)
	}
	if got := symbolCount(t, repo.Root); got != 1 {
		t.Errorf("%d symbols, want the 1 from before the update", got)
	}
}
