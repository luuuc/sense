package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/luuuc/sense/internal/model"
)

// A file's hash says that this version of it is indexed, links included. An
// update blanks the hashes of the files it is about to write and stores the
// real ones once their links are in. An update that dies in between leaves
// them blank, so the next one sees unfinished files and does them again.

// MarkUnlinked blanks the stored hash of the given files.
func (a *Adapter) MarkUnlinked(ctx context.Context, fileIDs []int64) error {
	return a.execIDChunks(ctx, "MarkUnlinked", fileIDs, `UPDATE sense_files SET hash = '' WHERE id IN (%s)`)
}

// SetFileHashes stores the hash of each file, by id. Call it inside a
// transaction when there are many.
func (a *Adapter) SetFileHashes(ctx context.Context, hashes map[int64]string) error {
	stmt, err := a.db.PrepareContext(ctx, `UPDATE sense_files SET hash = ? WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("sqlite SetFileHashes: %w", err)
	}
	defer func() { _ = stmt.Close() }()
	for id, hash := range hashes {
		if _, err := stmt.ExecContext(ctx, hash, id); err != nil {
			return fmt.Errorf("sqlite SetFileHashes: %w", err)
		}
	}
	return nil
}

// DeclaredSymbol is what other files can tell apart about a symbol.
type DeclaredSymbol struct {
	Name      string
	Qualified string
	Kind      string
}

// DeclaredSymbols returns the symbols of each given file.
func (a *Adapter) DeclaredSymbols(ctx context.Context, fileIDs []int64) (map[int64][]DeclaredSymbol, error) {
	out := make(map[int64][]DeclaredSymbol, len(fileIDs))
	err := a.queryIDChunks(ctx, "DeclaredSymbols", fileIDs, func(in string) string {
		return `SELECT file_id, name, qualified, kind FROM sense_symbols WHERE file_id IN (` + in + `)`
	}, func(rows *sql.Rows) error {
		var id int64
		var s DeclaredSymbol
		if err := rows.Scan(&id, &s.Name, &s.Qualified, &s.Kind); err != nil {
			return err
		}
		out[id] = append(out[id], s)
		return nil
	})
	return out, err
}

// TypeLink is a link that decides where the members of a type are looked up:
// its bases, its mixins and the types its fields hold.
type TypeLink struct {
	Source string
	Kind   model.EdgeKind
	Target string
}

// TypeLinks returns the type links written in each given file. The ones a pass
// derived (Go satisfaction, Rails macros) have no line and are left out.
func (a *Adapter) TypeLinks(ctx context.Context, fileIDs []int64) (map[int64][]TypeLink, error) {
	kinds := model.SQLKindList([]model.EdgeKind{model.EdgeInherits, model.EdgeIncludes, model.EdgeComposes})
	out := map[int64][]TypeLink{}
	err := a.queryIDChunks(ctx, "TypeLinks", fileIDs, func(in string) string {
		return `SELECT s.file_id, s.qualified, e.kind, t.qualified FROM sense_edges e
			JOIN sense_symbols s ON s.id = e.source_id
			JOIN sense_symbols t ON t.id = e.target_id
			WHERE e.line IS NOT NULL AND e.kind IN (` + kinds + `) AND s.file_id IN (` + in + `)`
	}, func(rows *sql.Rows) error {
		var id int64
		var l TypeLink
		if err := rows.Scan(&id, &l.Source, &l.Kind, &l.Target); err != nil {
			return err
		}
		out[id] = append(out[id], l)
		return nil
	})
	return out, err
}

// QualifiedNames returns the qualified names of the symbols carrying each name.
func (a *Adapter) QualifiedNames(ctx context.Context, names []string) (map[string][]string, error) {
	args, _ := json.Marshal(names) // a list of strings always encodes
	rows, err := a.db.QueryContext(ctx, `SELECT DISTINCT name, qualified FROM sense_symbols
		WHERE name IN (SELECT value FROM json_each(?))`, string(args))
	if err != nil {
		return nil, fmt.Errorf("sqlite QualifiedNames: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]string{}
	for rows.Next() {
		var name, qualified string
		if err := rows.Scan(&name, &qualified); err != nil {
			return nil, fmt.Errorf("sqlite QualifiedNames: %w", err)
		}
		out[name] = append(out[name], qualified)
	}
	return out, rows.Err()
}

// walkOrder is the SQL key that sorts a path column the way a scan walks the
// tree: a folder's content comes before the file next to it that starts with
// the folder's name (foo/bar.rb, then foo.rb).
func walkOrder(column string) string { return `replace(` + column + `, '/', char(1))` }

// FilesLinkedTo returns the files with a link to a symbol called name in a file
// that a scan meets between two given ones, in either order, both included.
func (a *Adapter) FilesLinkedTo(ctx context.Context, name, one, other string) ([]int64, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT DISTINCT e.file_id FROM sense_symbols s
		JOIN sense_files f ON f.id = s.file_id
		JOIN sense_edges e ON e.target_id = s.id
		WHERE s.name = ?1 AND `+walkOrder("f.path")+` BETWEEN min(`+walkOrder("?2")+`, `+walkOrder("?3")+`)
			AND max(`+walkOrder("?2")+`, `+walkOrder("?3")+`)`, name, one, other)
	if err != nil {
		return nil, fmt.Errorf("sqlite FilesLinkedTo: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("sqlite FilesLinkedTo: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
