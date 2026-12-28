package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
)

// first_load.go writes the symbols of an index that has none. Every symbol
// written updates the search table and each index of sense_symbols; built once
// from the finished table, they cost a fraction of that. On 45,000 files it
// takes half the time of the write.

// loadTriggers are the triggers that keep the search table in step.
var loadTriggers = []string{
	"sense_symbols_fts_insert", "sense_symbols_fts_delete",
	"sense_symbols_fts_update", "sense_symbols_fts_update_after",
}

// loadIndexes are the indexes of sense_symbols that writing a file does not
// read. idx_sense_symbols_file_id stays: replacing a file's symbols reads it.
var loadIndexes = []string{
	"idx_sense_symbols_name", "idx_sense_symbols_qualified",
	"idx_sense_symbols_kind", "idx_sense_symbols_parent_id",
}

// LoadSymbols runs load, which writes the symbols of an index that holds no
// file, then builds the search table and the indexes it set aside. A load
// that fails still leaves them whole; one that is killed is completed by the
// next Open (see completeLoad). A query during the load is slower and finds
// nothing by keyword, as on an index that is not scanned yet.
func (a *Adapter) LoadSymbols(ctx context.Context, load func() error) error {
	var drops []string
	for _, name := range loadTriggers {
		drops = append(drops, "DROP TRIGGER IF EXISTS "+name)
	}
	for _, name := range loadIndexes {
		drops = append(drops, "DROP INDEX IF EXISTS "+name)
	}
	if err := execAll(ctx, a.db, drops); err != nil {
		return fmt.Errorf("sqlite LoadSymbols: %w", err)
	}
	err := load()
	// The index is completed even when the scan is cancelled.
	return cmp.Or(err, completeLoad(context.WithoutCancel(ctx), a.db))
}

// loadInterrupted reports whether a load was killed before it completed:
// there are symbols, and no trigger to have told the search table of them.
func loadInterrupted(ctx context.Context, db *sql.DB) bool {
	var interrupted bool
	_ = db.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM sense_symbols)
		   AND NOT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'trigger' AND name = ?)`,
		loadTriggers[0]).Scan(&interrupted)
	return interrupted
}

// completeLoad builds what LoadSymbols set aside: the indexes, the search
// table from the symbols, and the triggers.
func completeLoad(ctx context.Context, db *sql.DB) error {
	build := append([]string{
		schemaSQL, // the indexes
		`INSERT INTO sense_symbols_fts(sense_symbols_fts) VALUES('rebuild')`,
	}, ftsTriggerStatements...)
	if err := execAll(ctx, db, build); err != nil {
		return fmt.Errorf("sqlite complete load: %w", err)
	}
	return nil
}

// execAll runs the statements in order and stops at the first that fails.
func execAll(ctx context.Context, db *sql.DB, statements []string) error {
	for _, stmt := range statements {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
