package sqlite

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func pruneFixture(t *testing.T, db *sql.DB, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("fixture %q: %v", s, err)
		}
	}
}

func countRows(t *testing.T, db *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", q, err)
	}
	return n
}

// Pruning a symbol that a child in another file points to detaches the child
// instead of tripping the parent_id foreign key, and the cascade removes the
// pruned symbol's edges.
func TestPruneFileSymbolsDetachesCrossFileChildren(t *testing.T) {
	db := openFaultDB(t)
	a := &Adapter{db: db}
	pruneFixture(t, db,
		`PRAGMA foreign_keys = ON`, // as the production DSN sets it
		`INSERT INTO sense_files (id, path, language, hash, symbols, indexed_at) VALUES (1, 'a.go', 'go', 'h', 2, 't'), (2, 'b.go', 'go', 'h', 1, 't')`,
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end) VALUES
			(10, 1, 'T', 'p.T', 'class', 1, 2), (11, 1, 'Gone', 'p.Gone', 'class', 3, 4),
			(20, 2, 'M', 'p.Gone.M', 'method', 1, 2)`,
		`UPDATE sense_symbols SET parent_id = 11 WHERE id = 20`,
		`INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence) VALUES (20, 11, 'calls', 2, 1.0)`,
	)

	if err := a.PruneFileSymbols(context.Background(), 1, []int64{10}); err != nil {
		t.Fatalf("PruneFileSymbols: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM sense_symbols WHERE id = 11`); n != 0 {
		t.Error("pruned symbol still present")
	}
	if n := countRows(t, db, `SELECT count(*) FROM sense_symbols WHERE id IN (10, 20)`); n != 2 {
		t.Errorf("kept symbols = %d, want 2", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM sense_symbols WHERE id = 20 AND parent_id IS NULL`); n != 1 {
		t.Error("cross-file child not detached")
	}
	if n := countRows(t, db, `SELECT count(*) FROM sense_edges`); n != 0 {
		t.Error("edge into pruned symbol survived the cascade")
	}
}

// DeleteParsedEdges spans more files than one 500-id chunk, and deletes only
// what an update writes back: the temporal edge comes from git history, which a
// live update does not read, so it stays.
func TestDeleteParsedEdgesKeepsTemporalEdges(t *testing.T) {
	db := openFaultDB(t)
	a := &Adapter{db: db}
	pruneFixture(t, db,
		`INSERT INTO sense_files (id, path, language, hash, symbols, indexed_at) VALUES (1, 'a.rb', 'ruby', 'h', 2, 't')`,
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end) VALUES
			(10, 1, 'A', 'A', 'class', 1, 5), (11, 1, 'run', 'A#run', 'method', 2, 3)`,
		`INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence) VALUES
			(NULL, 10, 'calls', 1, 0.8), (NULL, 10, 'calls', 1, 0.8),
			(11, 10, 'calls', 1, 1.0), (10, 10, 'inherits', 1, 0.9),
			(11, 10, 'tests', 1, 0.8), (11, 10, 'composes', 1, 0.8), (11, 10, 'temporal', 1, 0.5)`,
	)
	ids := make([]int64, 600)
	for i := range ids {
		ids[i] = int64(1000 + i)
	}
	ids[599] = 1 // the real file sits in the second chunk

	if err := a.DeleteParsedEdges(context.Background(), ids); err != nil {
		t.Fatalf("DeleteParsedEdges: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM sense_edges WHERE kind <> 'temporal'`); n != 0 {
		t.Errorf("edges left = %d, want 0", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM sense_edges WHERE kind = 'temporal'`); n != 1 {
		t.Errorf("temporal edges = %d, want 1", n)
	}
}

func TestPruneFileSymbolsErrors(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		arm     func()
		wantErr string
	}{
		{"scan", func() { armRowsFault("SELECT id FROM sense_symbols WHERE file_id", rowsFaultScan) }, "PruneFileSymbols scan"},
		{"rows", func() { armRowsFault("SELECT id FROM sense_symbols WHERE file_id", rowsFaultNext) }, "PruneFileSymbols rows"},
		{"exec", func() { armFault("DELETE FROM sense_symbols WHERE id IN") }, "sqlite PruneFileSymbols"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openFaultDB(t)
			a := &Adapter{db: db}
			pruneFixture(t, db,
				`INSERT INTO sense_files (id, path, language, hash, symbols, indexed_at) VALUES (1, 'a.go', 'go', 'h', 1, 't')`,
				`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end) VALUES (11, 1, 'Gone', 'p.Gone', 'class', 1, 2)`,
			)
			tc.arm()
			defer disarmFault()
			defer disarmRowsFault()

			err := a.PruneFileSymbols(ctx, 1, nil)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}

	t.Run("query", func(t *testing.T) {
		db := openFaultDB(t)
		a := &Adapter{db: db}
		_ = db.Close()
		if err := a.PruneFileSymbols(ctx, 1, nil); err == nil {
			t.Error("expected an error on a closed database")
		}
	})
}
