package scan

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/sqlite"
)

// faultPruneStore fails PruneFileSymbols, the one call that removes a changed
// file's deleted symbols, so the write path's error return can be driven.
type faultPruneStore struct {
	*sqlite.Adapter
}

func (f *faultPruneStore) PruneFileSymbols(context.Context, int64, []int64) error {
	return errors.New("boom")
}

// A failed prune must fail the file's write, not leave deleted symbols behind
// silently.
func TestWriteFileFailsWhenPruneFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	adapter := openIndex(t, dir)
	defer func() { _ = adapter.Close() }()
	h := &harness{
		ctx:       context.Background(),
		idx:       &faultPruneStore{Adapter: adapter},
		out:       io.Discard,
		warn:      io.Discard,
		collector: newWarningCollector(),
		progress:  &progress{},
		seenPaths: map[string]bool{},
	}

	_, err := h.writeFileInner(classFile("a.rb", "A"))
	if err == nil || !strings.Contains(err.Error(), "prune symbols") {
		t.Fatalf("err = %v, want a prune symbols error", err)
	}
}

// faultDeleteEdgesStore fails DeleteParsedEdges, the call that clears a
// changed file's old edges before its fresh ones are written.
type faultDeleteEdgesStore struct {
	*sqlite.Adapter
}

func (f *faultDeleteEdgesStore) DeleteParsedEdges(context.Context, []int64) error {
	return errors.New("boom")
}

// A failed edge delete must fail the resolve pass: writing the fresh edges on
// top of the old ones would duplicate them.
func TestResolveFailsWhenEdgeDeleteFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	adapter := openIndex(t, dir)
	defer func() { _ = adapter.Close() }()
	h := &harness{
		ctx:            context.Background(),
		idx:            &faultDeleteEdgesStore{Adapter: adapter},
		out:            io.Discard,
		warn:           io.Discard,
		collector:      newWarningCollector(),
		progress:       &progress{},
		seenPaths:      map[string]bool{},
		changedFileIDs: []int64{1},
	}
	h.pendingEdges = []pendingEdge{{SourceID: 1, TargetName: "B", Kind: "calls", FileID: 1, Confidence: 1.0}}

	if err := h.resolveAndWriteEdges(); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want the injected delete failure", err)
	}
}
