package scan

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

// newWalkHarness builds a harness with the per-file walk machinery wired up
// (warning sinks, seen-path set) around the given store.
func newWalkHarness(idx indexStore) *harness {
	return &harness{
		ctx:       context.Background(),
		idx:       idx,
		out:       io.Discard,
		warn:      io.Discard,
		collector: newWarningCollector(),
		progress:  &progress{},
		seenPaths: map[string]bool{},
	}
}

// TestProcessFileWriteErrorWarns covers processFiles' write-failure branch: the
// file parses, but its write fails, so processFiles records a warning and the
// file, and indexes nothing rather than crashing the live update.
func TestProcessFileWriteErrorWarns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeSource(t, dir, "a.rb", "class A\nend\n")
	adapter := openIndex(t, dir)
	t.Cleanup(func() { _ = adapter.Close() })

	h := newWalkHarness(&faultWriteStore{Adapter: adapter, failPath: "a.rb"})
	if err := h.processFiles(dir, []string{"a.rb"}, nil); err != nil {
		t.Fatal(err)
	}

	if h.indexed != 0 {
		t.Errorf("indexed = %d, want 0 (the write failed)", h.indexed)
	}
	if got := h.collector.count(); got != 1 {
		t.Errorf("warnings = %d, want 1 (the failed write)", got)
	}
	if !slices.Equal(h.failed, []string{"a.rb"}) {
		t.Errorf("failed = %v, want a.rb", h.failed)
	}
}

// faultDeleteFileStore fails DeleteFile, the write that removes a gone
// file inside beginUpdate's transaction.
type faultDeleteFileStore struct {
	*sqlite.Adapter
}

func (f *faultDeleteFileStore) DeleteFile(context.Context, string) error {
	return errors.New("injected DeleteFile failure")
}

// A gone file that cannot be deleted fails the update, and the marks set in the
// same transaction go with it.
func TestGoneFileDeleteErrorPropagates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	adapter := openIndex(t, dir)
	t.Cleanup(func() { _ = adapter.Close() })
	for _, rel := range []string{"gone.rb", "kept.rb"} {
		if _, err := adapter.WriteFile(ctx, &model.File{Path: rel, Language: "ruby", Hash: "h", IndexedAt: time.Now().UTC()}); err != nil {
			t.Fatalf("seed file: %v", err)
		}
	}
	h := newWalkHarness(&faultDeleteFileStore{Adapter: adapter})
	if err := h.accountAndWrite(nil, nil, map[string]sqlite.CachedFile{"gone.rb": {ID: 1, Hash: "h"}}); err == nil {
		t.Error("full scan: expected the delete error")
	}
	writeSource(t, dir, "kept.rb", "class Kept\nend\n")
	if err := h.processFiles(dir, []string{"kept.rb"}, []string{"gone.rb"}); err == nil {
		t.Error("live update: expected the delete error")
	}
	if _, hash, err := adapter.FileMeta(ctx, "kept.rb"); err != nil || hash != "h" {
		t.Errorf("kept.rb hash = %q (%v), want it unmarked", hash, err)
	}
}
