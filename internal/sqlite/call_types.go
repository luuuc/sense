package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// CallType is a type that one symbol calls a method on.
type CallType struct{ Source, Target, Type int64 }

// WriteCallTypes stores the types of calls the index holds.
func (a *Adapter) WriteCallTypes(ctx context.Context, calls []CallType) error {
	stmt, err := a.db.PrepareContext(ctx, `INSERT OR IGNORE INTO sense_call_types (edge_id, type_id)
		SELECT id, ?3 FROM sense_edges WHERE source_id = ?1 AND target_id = ?2 AND kind = 'calls'`)
	if err != nil {
		return fmt.Errorf("sqlite WriteCallTypes: %w", err)
	}
	defer func() { _ = stmt.Close() }()
	for _, c := range calls {
		if _, err := stmt.ExecContext(ctx, c.Source, c.Target, c.Type); err != nil {
			return fmt.Errorf("sqlite WriteCallTypes: %w", err)
		}
	}
	return nil
}

// CallTypes returns what WriteCallTypes stored of the calls written in the
// given files, by file.
func (a *Adapter) CallTypes(ctx context.Context, fileIDs []int64) (map[int64]map[CallType]bool, error) {
	out := map[int64]map[CallType]bool{}
	err := a.queryIDChunks(ctx, "CallTypes", fileIDs, func(in string) string {
		return `SELECT e.file_id, e.source_id, e.target_id, t.type_id
			FROM sense_symbols s JOIN sense_edges e ON e.source_id = s.id AND e.kind = 'calls'
			JOIN sense_call_types t ON t.edge_id = e.id
			WHERE s.file_id IN (` + in + `)`
	}, func(rows *sql.Rows) error {
		var file int64
		var c CallType
		if err := rows.Scan(&file, &c.Source, &c.Target, &c.Type); err != nil {
			return err
		}
		if out[file] == nil {
			out[file] = map[CallType]bool{}
		}
		out[file][c] = true
		return nil
	})
	return out, err
}

// markCallsOnOtherTypes records each call to a parent's method with known types,
// and whether it may run one of the overrides: when some class is both of the
// type and of the override's class. That class may be a third one, which
// inherits the method from one and is of the other's type.
func markCallsOnOtherTypes(ctx context.Context, db *sql.DB, runs map[InheritedCall]bool, overrides []any) error {
	return markCalls(ctx, db, runs, `WITH RECURSIVE pair(method, parent) AS (VALUES (?,?)`+strings.Repeat(",(?,?)", len(overrides)/2-1)+`),
		class(id) AS (SELECT DISTINCT own.parent_id FROM pair JOIN sense_symbols own ON own.id = pair.method),
		kin(class, type) AS (
			SELECT id, id FROM class
			UNION
			SELECT below.class, e.source_id FROM kin AS below
			JOIN sense_edges e ON e.target_id = below.type AND e.kind = 'inherits' AND e.source_id IS NOT NULL
		),
		typed(class, type) AS (
			SELECT class, type FROM kin
			UNION
			SELECT typed.class, e.target_id FROM typed
			JOIN sense_edges e ON e.source_id = typed.type AND e.kind = 'inherits'
		)
		SELECT e.source_id, pair.parent, max((own.parent_id, t.type_id) IN (SELECT class, type FROM typed))
		FROM pair
		JOIN sense_symbols own ON own.id = pair.method
		JOIN sense_edges e ON e.target_id = pair.parent AND e.kind = 'calls'
		JOIN sense_call_types t ON t.edge_id = e.id
		GROUP BY e.source_id, pair.parent`, overrides)
}
