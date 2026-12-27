package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
)

// DispatchMethodIDs finds methods that share a name with the given method
// but live on types connected through inherits edges. This covers both
// directions: if the method's parent is an interface, returns methods on
// implementing types; if the parent is a concrete type, returns methods on
// the interfaces it implements, itself or through a parent class. Returns nil when the symbol has no parent
// or no dispatch equivalents exist.
func DispatchMethodIDs(ctx context.Context, db *sql.DB, symbolID int64) ([]int64, error) {
	var name string
	var parentID sql.NullInt64
	var parentKind sql.NullString
	err := db.QueryRowContext(ctx,
		`SELECT s.name, s.parent_id, p.kind
		 FROM sense_symbols s
		 LEFT JOIN sense_symbols p ON p.id = s.parent_id
		 WHERE s.id = ?`, symbolID,
	).Scan(&name, &parentID, &parentKind)
	if err != nil {
		return nil, fmt.Errorf("dispatch: lookup symbol %d: %w", symbolID, err)
	}
	if !parentID.Valid {
		return nil, nil
	}

	if parentKind.String == "interface" {
		return dispatchFromInterface(ctx, db, parentID.Int64, name)
	}
	return dispatchFromConcrete(ctx, db, parentID.Int64, name)
}

// dispatchFromInterface: parent is an interface → find methods with the
// same name on types that inherit from this interface.
func dispatchFromInterface(ctx context.Context, db *sql.DB, ifaceID int64, methodName string) ([]int64, error) {
	const q = `SELECT m.id
		FROM sense_edges e
		JOIN sense_symbols m ON m.parent_id = e.source_id AND m.name = ?
		WHERE e.target_id = ? AND e.kind = 'inherits' AND e.source_id IS NOT NULL`

	return Column[int64](ctx, db, q, methodName, ifaceID)
}

// dispatchFromConcrete: parent is a concrete type → find methods with the
// same name on the interfaces it implements, itself or through what it
// inherits from.
func dispatchFromConcrete(ctx context.Context, db *sql.DB, typeID int64, methodName string) ([]int64, error) {
	const q = `WITH RECURSIVE above(type) AS (
			SELECT ?
			UNION
			SELECT e.target_id FROM above
			JOIN sense_edges e ON e.source_id = above.type AND e.kind = 'inherits'
		)
		SELECT m.id FROM above
		JOIN sense_symbols iface ON iface.id = above.type AND iface.kind = 'interface'
		JOIN sense_symbols m ON m.parent_id = iface.id AND m.name = ?`

	return Column[int64](ctx, db, q, typeID, methodName)
}

// OverriddenMethodIDs returns the parent-class methods the given method
// overrides, the nearest class first.
func OverriddenMethodIDs(ctx context.Context, db *sql.DB, methodID int64) ([]int64, error) {
	// height stops at 2, "not the nearest": counting on would make every turn
	// of an inheritance loop a new row, and the query would never end.
	const q = `WITH RECURSIVE above(type, height) AS (
			SELECT parent_id, 0 FROM sense_symbols WHERE id = ?
			UNION
			SELECT e.target_id, min(above.height + 1, 2) FROM above
			JOIN sense_edges e ON e.source_id = above.type AND e.kind = 'inherits'
		)
		SELECT m.id FROM above
		JOIN sense_symbols class ON class.id = above.type AND class.kind != 'interface'
		JOIN sense_symbols m ON m.parent_id = class.id
		JOIN sense_symbols own ON own.id = ? AND own.name = m.name AND own.parent_id != m.parent_id
		WHERE ` + Overridable + `
		GROUP BY m.id
		ORDER BY min(above.height), m.id`

	return Column[int64](ctx, db, q, methodID, methodID)
}

// Overridable is the SQL condition for a parent class's method m to be one a
// child's method of the same name replaces: a private method and a constructor
// always run as written, and so does Ruby's Base.call, whose receiver is the
// class itself. The + keeps SQLite from starting at every method there is.
const Overridable = `+m.kind = 'method' AND coalesce(m.visibility, '') != 'private'
	AND m.name NOT IN ('constructor', '__construct', '__init__')
	AND NOT EXISTS (SELECT 1 FROM sense_files f WHERE f.id = m.file_id AND (
		f.language = 'swift' AND m.name = 'init'
		OR f.language = 'ruby' AND (m.name = 'initialize' OR m.qualified LIKE '%.' || m.name)))`

// Override pairs a method with the one it overrides, or implements, in a type
// above its own.
type Override struct{ Method, Parent int64 }

// InheritedCall is a call to a method of a parent that runs none of the
// overrides asked about.
type InheritedCall struct{ Caller, Parent int64 }

// InheritedCalls returns the calls to the overridden methods that never run one
// of the overrides. Two things tell:
//   - The caller is another child of the parent class. Calling update() or
//     super.update() on itself, it runs what it inherits. A class between the
//     parent and the override is no such child, and a route is one, as it names
//     the one controller it runs. A child of an interface tells nothing: it may
//     be a wrapper around another implementation.
//   - The call is made on a type that no class shares with the override's (see
//     CallType). This holds for interfaces too.
func InheritedCalls(ctx context.Context, db *sql.DB, overrides []Override) (map[InheritedCall]struct{}, error) {
	byChild, onType := map[InheritedCall]bool{}, map[InheritedCall]bool{}
	for batch := range slices.Chunk(overrides, 400) {
		args := make([]any, 0, 2*len(batch))
		for _, o := range batch {
			args = append(args, o.Method, o.Parent)
		}
		if err := markInheritedCalls(ctx, db, byChild, args); err != nil {
			return nil, err
		}
		if err := markCallsOnOtherTypes(ctx, db, onType, args); err != nil {
			return nil, err
		}
	}
	out := map[InheritedCall]struct{}{}
	for _, runs := range []map[InheritedCall]bool{byChild, onType} {
		for call, runsOverride := range runs {
			if !runsOverride {
				out[call] = struct{}{}
			}
		}
	}
	return out, nil
}

// markInheritedCalls records each call from a child class of an overridden
// method's class, and whether it may run one of its overrides.
func markInheritedCalls(ctx context.Context, db *sql.DB, runs map[InheritedCall]bool, overrides []any) error {
	const above = `(WITH RECURSIVE above(type) AS (
			SELECT target_id FROM sense_edges WHERE source_id = %s AND kind = 'inherits'
			UNION
			SELECT up.target_id FROM above JOIN sense_edges up ON up.source_id = above.type AND up.kind = 'inherits'
		) SELECT type FROM above)`
	return markCalls(ctx, db, runs, `WITH pair(method, parent) AS (VALUES (?,?)`+strings.Repeat(",(?,?)", len(overrides)/2-1)+`)
		SELECT caller.id, m.id, max(coalesce(caller.parent_id, 0) IN `+fmt.Sprintf(above, "own.parent_id")+`)
		FROM pair
		JOIN sense_symbols own ON own.id = pair.method
		JOIN sense_symbols m ON m.id = pair.parent
		JOIN sense_symbols class ON class.id = m.parent_id AND class.kind != 'interface'
		JOIN sense_edges e ON e.target_id = m.id AND e.kind = 'calls'
		JOIN sense_symbols caller ON caller.id = e.source_id
		WHERE caller.qualified LIKE 'route:%' OR m.parent_id IN `+fmt.Sprintf(above, "caller.parent_id")+`
		GROUP BY caller.id, m.id`, overrides)
}

// markCalls runs a query for calls, by caller and method called, and whether
// each may run an override.
func markCalls(ctx context.Context, db *sql.DB, runs map[InheritedCall]bool, q string, overrides []any) error {
	rows, err := db.QueryContext(ctx, q, overrides...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var call InheritedCall
		var runsOverride bool
		if err := rows.Scan(&call.Caller, &call.Parent, &runsOverride); err != nil {
			return err
		}
		runs[call] = runs[call] || runsOverride
	}
	return rows.Err()
}

// InterfaceMethodKey identifies a method on an implementing type by its
// parent type ID and method name.
type InterfaceMethodKey struct {
	ParentID   int64
	MethodName string
}

// InterfaceAliveMethods finds interface methods that have callers, then maps
// those to all types that implement those interfaces. Returns a set of
// (implementor_parent_id, method_name) pairs. This is the bulk variant of
// DispatchMethodIDs, used by dead-code detection.
func InterfaceAliveMethods(ctx context.Context, db *sql.DB) (map[InterfaceMethodKey]struct{}, error) {
	const q = `SELECT impl.source_id, im.name
		FROM sense_symbols im
		JOIN sense_edges ie ON ie.target_id = im.id AND ie.kind = 'calls'
		JOIN sense_symbols iface ON im.parent_id = iface.id AND iface.kind = 'interface'
		JOIN sense_edges impl ON impl.target_id = iface.id AND impl.kind = 'inherits' AND impl.source_id IS NOT NULL
		GROUP BY impl.source_id, im.name`

	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[InterfaceMethodKey]struct{})
	for rows.Next() {
		var parentID int64
		var methodName string
		if err := rows.Scan(&parentID, &methodName); err != nil {
			return nil, err
		}
		out[InterfaceMethodKey{ParentID: parentID, MethodName: methodName}] = struct{}{}
	}
	return out, rows.Err()
}

// Column returns the only column of a query's rows.
func Column[T any](ctx context.Context, db *sql.DB, q string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []T
	for rows.Next() {
		var v T
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
