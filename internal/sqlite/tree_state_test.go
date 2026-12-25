package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/sqlite"
)

func TestTreeStateGetsANewVersionAtEverySave(t *testing.T) {
	ctx := context.Background()
	a, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()

	if state, version, err := a.TreeState(ctx); state != nil || version != 0 || err != nil {
		t.Fatalf("new index: %q, %d, %v", state, version, err)
	}
	var last int64
	for _, text := range []string{"one", "two", "two"} {
		saved, err := a.SaveTreeState(ctx, []byte(text))
		if err != nil || saved <= last {
			t.Fatalf("save %q: version %d after %d, %v", text, saved, last, err)
		}
		state, version, err := a.TreeState(ctx)
		if err != nil || string(state) != text || version != saved {
			t.Errorf("read %q, %d, %v; want %q, %d", state, version, err, text, saved)
		}
		last = saved
	}

	// A rebuild empties the index, so nothing may call it current.
	if err := a.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	if version, err := a.TreeStateVersion(ctx); version != 0 || err != nil {
		t.Errorf("after a rebuild: version %d, %v", version, err)
	}
	if version, err := a.SaveTreeState(ctx, []byte("new")); err != nil || version <= last {
		t.Errorf("version %d is not new, last was %d (%v)", version, last, err)
	}
}

func TestTreeStateOnAClosedIndex(t *testing.T) {
	ctx := context.Background()
	a, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	if _, err := a.TreeStateVersion(ctx); err == nil {
		t.Error("TreeStateVersion: no error")
	}
	if _, _, err := a.TreeState(ctx); err == nil {
		t.Error("TreeState: no error")
	}
	if _, err := a.SaveTreeState(ctx, nil); err == nil {
		t.Error("SaveTreeState: no error")
	}
	if _, err := a.HasUnfinishedFiles(ctx); err == nil {
		t.Error("HasUnfinishedFiles: no error")
	}
}
