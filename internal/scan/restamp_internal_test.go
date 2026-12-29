package scan

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

type faultStampStore struct {
	indexStore
}

func (f *faultStampStore) StampFiles(context.Context, []int64, time.Time) error {
	return errors.New("boom")
}

// A failed restamp only leaves files reading stale: it must warn, not fail.
func TestRestampUnchangedWarnsOnWriteFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	h := &harness{
		ctx:          context.Background(),
		idx:          &faultStampStore{indexStore: openIndex(t, dir)},
		warn:         io.Discard,
		collector:    newWarningCollector(),
		progress:     &progress{},
		unchangedIDs: []int64{1},
	}
	h.restampUnchanged()

	if got := h.collector.format(); !strings.Contains(got, "restamp unchanged files") {
		t.Fatalf("want a restamp warning, got %q", got)
	}
}

// A parsed file is stamped with the scan's start, not the moment it is
// written: an edit landing after the file was read but before its write
// keeps an mtime newer than the stamp and still reads as stale.
func TestWrittenFileStampedWithScanStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adapter := openIndex(t, t.TempDir())
	defer func() { _ = adapter.Close() }()

	started := time.Date(2030, 1, 2, 3, 4, 5, 6, time.UTC)
	h := &harness{
		ctx:       ctx,
		idx:       adapter,
		out:       io.Discard,
		warn:      io.Discard,
		collector: newWarningCollector(),
		progress:  &progress{},
		seenPaths: map[string]bool{},
		startedAt: started,
	}
	if err := h.flushBatch([]*fileResult{classFile("a.rb", "A")}); err != nil {
		t.Fatalf("flushBatch: %v", err)
	}

	var got string
	if err := adapter.DB().QueryRowContext(ctx,
		`SELECT indexed_at FROM sense_files WHERE path = 'a.rb'`).Scan(&got); err != nil {
		t.Fatalf("read indexed_at: %v", err)
	}
	if want := started.Format(time.RFC3339Nano); got != want {
		t.Errorf("indexed_at = %s, want the scan start %s", got, want)
	}
}
