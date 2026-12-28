package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

// searchable reports how many symbols the search table finds for a word, and
// whether the four indexes and the triggers a first load sets aside are there.
func searchable(t *testing.T, a *sqlite.Adapter, word string) (found, indexes, triggers int) {
	t.Helper()
	ctx := context.Background()
	for query, into := range map[string]*int{
		`SELECT COUNT(*) FROM sense_symbols_fts WHERE sense_symbols_fts MATCH '` + word + `'`:                        &found,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'sense_symbols' AND sql IS NOT NULL`: &indexes,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND name LIKE 'sense_symbols_fts_%'`:              &triggers,
	} {
		if err := a.DB().QueryRowContext(ctx, query).Scan(into); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	return found, indexes, triggers
}

func writeSymbol(t *testing.T, a *sqlite.Adapter, fileID int64, name string) {
	t.Helper()
	_, err := a.WriteSymbol(context.Background(), &model.Symbol{
		FileID: fileID, Name: name, Qualified: "pkg." + name, Kind: "function", LineStart: 1, LineEnd: 2,
	})
	if err != nil {
		t.Fatalf("WriteSymbol(%s): %v", name, err)
	}
}

func TestLoadSymbolsLeavesTheIndexWhole(t *testing.T) {
	a := openTestDB(t)
	fid := seedFile(t, a, "pkg/a.go", "go", "h1")

	err := a.LoadSymbols(context.Background(), func() error {
		writeSymbol(t, a, fid, "refund")
		if _, indexes, triggers := searchable(t, a, "refund"); indexes != 1 || triggers != 0 {
			t.Errorf("during the load: %d indexes and %d triggers, want 1 and 0", indexes, triggers)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("LoadSymbols: %v", err)
	}
	if found, indexes, triggers := searchable(t, a, "refund"); found != 1 || indexes != 5 || triggers != 4 {
		t.Errorf("after the load: found %d, %d indexes, %d triggers, want 1, 5, 4", found, indexes, triggers)
	}

	// A symbol written after the load is searchable through the triggers.
	writeSymbol(t, a, fid, "charge")
	if found, _, _ := searchable(t, a, "charge"); found != 1 {
		t.Errorf("symbol written after the load: found %d, want 1", found)
	}
}

func TestLoadSymbolsThatFailsLeavesTheIndexWhole(t *testing.T) {
	a := openTestDB(t)
	fid := seedFile(t, a, "pkg/a.go", "go", "h1")
	stop := errors.New("stop")

	err := a.LoadSymbols(context.Background(), func() error {
		writeSymbol(t, a, fid, "refund")
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("LoadSymbols = %v, want the load's error", err)
	}
	if found, indexes, triggers := searchable(t, a, "refund"); found != 1 || indexes != 5 || triggers != 4 {
		t.Errorf("found %d, %d indexes, %d triggers, want 1, 5, 4", found, indexes, triggers)
	}
}

// A process killed during the load leaves symbols the search table has not
// seen. The next Open completes it.
func TestOpenCompletesAnInterruptedLoad(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	a, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	fid := seedFile(t, a, "pkg/a.go", "go", "h1")
	_ = a.LoadSymbols(ctx, func() error {
		writeSymbol(t, a, fid, "refund")
		return a.Close() // nothing after the load can run
	})

	a, err = sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	if found, indexes, triggers := searchable(t, a, "refund"); found != 1 || indexes != 5 || triggers != 4 {
		t.Errorf("found %d, %d indexes, %d triggers, want 1, 5, 4", found, indexes, triggers)
	}
}

func TestLoadSymbolsOnAClosedIndexRunsNothing(t *testing.T) {
	a := openTestDB(t)
	_ = a.Close()
	ran := false
	err := a.LoadSymbols(context.Background(), func() error { ran = true; return nil })
	if err == nil || ran {
		t.Errorf("LoadSymbols = %v, load ran = %v; want an error and no load", err, ran)
	}
}
