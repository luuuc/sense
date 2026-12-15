package scan

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

type faultTouchStore struct {
	indexStore
}

func (f *faultTouchStore) TouchFiles(context.Context, []int64, time.Time) error {
	return errors.New("boom")
}

// A failed restamp only leaves files reading stale: it must warn, not fail.
func TestRestampUnchangedWarnsOnWriteFailure(t *testing.T) {
	dir := t.TempDir()
	h := &harness{
		ctx:          context.Background(),
		idx:          &faultTouchStore{indexStore: openIndex(t, dir)},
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
