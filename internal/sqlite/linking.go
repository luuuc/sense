package sqlite

import (
	"context"
	"database/sql"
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

// walkOrder is the SQL key that sorts a path column the way a scan walks the
// tree: a folder's content comes before the file next to it that starts with
// the folder's name (foo/bar.rb, then foo.rb).
func walkOrder(column string) string { return `replace(` + column + `, '/', char(1))` }

// FilesLinkedTo returns the files with a link to, or a call on, a symbol called
// name in a file that a scan meets between two given ones, in either order, both included.
func (a *Adapter) FilesLinkedTo(ctx context.Context, name, one, other string) ([]int64, error) {
	rows, err := a.db.QueryContext(ctx, `WITH named(id) AS (SELECT s.id FROM sense_symbols s
			JOIN sense_files f ON f.id = s.file_id
			WHERE s.name = ?1 AND `+walkOrder("f.path")+` BETWEEN min(`+walkOrder("?2")+`, `+walkOrder("?3")+`)
				AND max(`+walkOrder("?2")+`, `+walkOrder("?3")+`))
		SELECT e.file_id FROM named JOIN sense_edges e ON e.target_id = named.id
		UNION
		SELECT e.file_id FROM named JOIN sense_call_types t ON t.type_id = named.id JOIN sense_edges e ON e.id = t.edge_id`, name, one, other)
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

// StoredRefs is the references of a file as the scan encoded them, and the hash
// of the text they were read from.
type StoredRefs struct {
	Hash string
	Data []byte
}

// SetFileRefs stores the references of a file.
func (a *Adapter) SetFileRefs(ctx context.Context, fileID int64, hash string, data []byte) error {
	_, err := a.db.ExecContext(ctx, `INSERT INTO sense_file_refs (file_id, hash, data) VALUES (?, ?, ?)
		ON CONFLICT(file_id) DO UPDATE SET hash = excluded.hash, data = excluded.data`, fileID, hash, data)
	if err != nil {
		return fmt.Errorf("sqlite SetFileRefs: %w", err)
	}
	return nil
}

// FileRefs returns the references of the given files that have some stored.
func (a *Adapter) FileRefs(ctx context.Context, fileIDs []int64) (map[int64]StoredRefs, error) {
	out := make(map[int64]StoredRefs, len(fileIDs))
	err := a.queryIDChunks(ctx, "FileRefs", fileIDs, func(in string) string {
		return `SELECT file_id, hash, data FROM sense_file_refs WHERE file_id IN (` + in + `)`
	}, func(rows *sql.Rows) error {
		var id int64
		var r StoredRefs
		err := rows.Scan(&id, &r.Hash, &r.Data)
		out[id] = r
		return err
	})
	return out, err
}

// SymbolIDs returns the ids of the symbols of each given file, by qualified name.
func (a *Adapter) SymbolIDs(ctx context.Context, fileIDs []int64) (map[int64]map[string]int64, error) {
	out := make(map[int64]map[string]int64, len(fileIDs))
	err := a.queryIDChunks(ctx, "SymbolIDs", fileIDs, func(in string) string {
		return `SELECT file_id, qualified, id FROM sense_symbols WHERE file_id IN (` + in + `)`
	}, func(rows *sql.Rows) error {
		var file, id int64
		var qualified string
		if err := rows.Scan(&file, &qualified, &id); err != nil {
			return err
		}
		if out[file] == nil {
			out[file] = map[string]int64{}
		}
		out[file][qualified] = id
		return nil
	})
	return out, err
}

// LinksFrom returns the links out of each given file, the ones DeleteParsedEdges
// would delete.
func (a *Adapter) LinksFrom(ctx context.Context, fileIDs []int64) (map[int64][]model.Edge, error) {
	out := make(map[int64][]model.Edge, len(fileIDs))
	const columns = `, e.source_id, e.target_id, e.kind, e.file_id, e.line, e.confidence FROM sense_edges e `
	for _, query := range []string{
		`SELECT e.file_id` + columns + `WHERE e.source_id IS NULL AND e.file_id IN (`,
		`SELECT s.file_id` + columns + `JOIN sense_symbols s ON s.id = e.source_id
			WHERE e.kind <> 'temporal' AND s.file_id IN (`,
	} {
		err := a.queryIDChunks(ctx, "LinksFrom", fileIDs, func(in string) string { return query + in + `)` }, func(rows *sql.Rows) error {
			var id int64
			var e model.Edge
			err := rows.Scan(&id, &e.SourceID, &e.TargetID, &e.Kind, &e.FileID, &e.Line, &e.Confidence)
			out[id] = append(out[id], e)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
