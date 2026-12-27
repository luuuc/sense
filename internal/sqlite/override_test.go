package sqlite_test

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/sqlite"
)

func openOverrides(t *testing.T, stmts ...string) *sqlite.Adapter {
	t.Helper()
	a, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	stmts = append([]string{`INSERT INTO sense_files (id, path, language, hash, symbols, indexed_at) VALUES (1, 'a.py', 'python', 'a', 0, '2026-01-01T00:00:00Z')`}, stmts...)
	for _, q := range stmts {
		if _, err := a.DB().ExecContext(context.Background(), q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	return a
}

// Child(30) extends Middle(20) extends Base(10), and Base names Child as its
// own parent: a loop a half-written file can leave in the index.
const overrideTree = `INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end, parent_id) VALUES
	(10, 1, 'Base', 'Base', 'class', 1, 9, NULL), (11, 1, 'save', 'Base.save', 'method', 2, 2, 10), (12, 1, '__init__', 'Base.__init__', 'method', 3, 3, 10),
	(20, 1, 'Middle', 'Middle', 'class', 10, 19, NULL), (21, 1, 'save', 'Middle.save', 'method', 11, 11, 20), (22, 1, 'flush', 'Middle.flush', 'method', 12, 12, 20),
	(30, 1, 'Child', 'Child', 'class', 20, 29, NULL), (31, 1, 'save', 'Child.save', 'method', 21, 21, 30), (32, 1, '__init__', 'Child.__init__', 'method', 22, 22, 30),
	(40, 1, 'Other', 'Other', 'class', 30, 39, NULL), (41, 1, 'sync', 'Other.sync', 'method', 31, 31, 40)`

const overrideEdges = `INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence) VALUES
	(30, 20, 'inherits', 1, 1.0), (20, 10, 'inherits', 1, 1.0), (10, 30, 'inherits', 1, 1.0), (40, 10, 'inherits', 1, 1.0),
	(22, 11, 'calls', 1, 1.0), (41, 11, 'calls', 1, 1.0)`

func TestOverriddenMethodIDsListsTheNearestFirst(t *testing.T) {
	a := openOverrides(t, overrideTree, overrideEdges)
	for method, want := range map[int64][]int64{31: {21, 11}, 32: nil} {
		got, err := sqlite.OverriddenMethodIDs(context.Background(), a.DB(), method)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("method %d overrides %v (%v), want %v", method, got, err, want)
		}
	}
}

func TestInheritedCallsKeepsAClassOnTheWay(t *testing.T) {
	a := openOverrides(t, overrideTree, `INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence) VALUES
		(30, 20, 'inherits', 1, 1.0), (20, 10, 'inherits', 1, 1.0), (40, 10, 'inherits', 1, 1.0), (22, 11, 'calls', 1, 1.0), (41, 11, 'calls', 1, 1.0)`)
	got, err := sqlite.InheritedCalls(context.Background(), a.DB(), []sqlite.Override{{Method: 31, Parent: 11}})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[sqlite.InheritedCall]struct{}{{Caller: 41, Parent: 11}: {}}; !maps.Equal(got, want) {
		t.Errorf("got %v, want Other.sync alone: Middle.flush may run Child.save", got)
	}
}

func TestInheritedCallsReportsFailure(t *testing.T) {
	a := openOverrides(t)
	_ = a.Close()
	if _, err := sqlite.InheritedCalls(context.Background(), a.DB(), []sqlite.Override{{Method: 31, Parent: 11}}); err == nil {
		t.Error("a failed lookup was swallowed")
	}
}
