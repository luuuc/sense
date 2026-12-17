package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/luuuc/sense/internal/model"
)

// DeleteFile removes a file and (via FK CASCADE) its symbols from the index.
// Children in OTHER files that hold a parent_id into the doomed symbols are
// detached first: parent_id carries no ON DELETE action, so the cascade
// would otherwise trip the foreign key. Detached children re-link when
// their own file is next scanned, or on a full rebuild. When a schema bump
// happens for any other reason, parent_id gains ON DELETE SET NULL and this
// detach retires. The two statements are not wrapped in a transaction here
// (InTx is raw BEGIN/COMMIT on the shared connection and callers may
// already hold one); a crash between them leaves detached children with a
// live parent — benign, it heals like any orphan.
func (a *Adapter) DeleteFile(ctx context.Context, path string) error {
	const detach = `
		UPDATE sense_symbols SET parent_id = NULL
		WHERE parent_id IN (
			SELECT s.id FROM sense_symbols s
			JOIN sense_files f ON f.id = s.file_id
			WHERE f.path = ?)`
	if _, err := a.db.ExecContext(ctx, detach, path); err != nil {
		return fmt.Errorf("sqlite DeleteFile detach: %w", err)
	}
	_, err := a.db.ExecContext(ctx, "DELETE FROM sense_files WHERE path = ?", path)
	if err != nil {
		return fmt.Errorf("sqlite DeleteFile: %w", err)
	}
	return nil
}

// parsedEdgeKinds are the edge kinds only a file's own parse writes, plus
// calls, whose one other writer (the naming pass) reruns on every scan. A
// changed file's edges of these kinds are rewritten from the fresh parse,
// so they can be deleted first. inherits, composes, tests and temporal also
// come from passes that an incremental scan does not rerun; they are kept.
const parsedEdgeKinds = `'calls', 'references', 'imports', 'includes'`

// DeleteParsedEdges deletes the edges the given files' last parse wrote: all
// their file-level edges (source_id NULL, only ever written by a parse) and
// their symbols' edges of parsedEdgeKinds. The scan calls it in the same
// transaction that writes the files' fresh edges, so a rescan replaces a
// file's edges instead of piling new ones on top of stale ones. Both
// statements seek through existing indexes.
func (a *Adapter) DeleteParsedEdges(ctx context.Context, fileIDs []int64) error {
	return a.execIDChunks(ctx, "DeleteParsedEdges", fileIDs,
		`DELETE FROM sense_edges WHERE source_id IS NULL AND file_id IN (%s)`,
		`DELETE FROM sense_edges WHERE kind IN (`+parsedEdgeKinds+`)
			AND source_id IN (SELECT id FROM sense_symbols WHERE file_id IN (%s))`)
}

// PruneFileSymbols deletes the file's symbols whose ids are not in keep: the
// ones a rescan of the file no longer produced. Children in other files are
// detached first, as in DeleteFile; FK cascades then remove the doomed
// symbols' edges and embeddings, and the FTS trigger their search rows.
func (a *Adapter) PruneFileSymbols(ctx context.Context, fileID int64, keep []int64) error {
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM sense_symbols WHERE file_id = ?`, fileID)
	if err != nil {
		return fmt.Errorf("sqlite PruneFileSymbols: %w", err)
	}
	kept := make(map[int64]bool, len(keep))
	for _, id := range keep {
		kept[id] = true
	}
	var doomed []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return fmt.Errorf("sqlite PruneFileSymbols scan: %w", err)
		}
		if !kept[id] {
			doomed = append(doomed, id)
		}
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("sqlite PruneFileSymbols rows: %w", err)
	}
	return a.execIDChunks(ctx, "PruneFileSymbols", doomed,
		`UPDATE sense_symbols SET parent_id = NULL WHERE parent_id IN (%s)`,
		`DELETE FROM sense_symbols WHERE id IN (%s)`)
}

// execIDChunks runs each statement over ids in chunks of 500, staying within
// SQLite's bound-parameter limit. Each statement holds one %s for the chunk's
// placeholder list.
func (a *Adapter) execIDChunks(ctx context.Context, name string, ids []int64, stmts ...string) error {
	const chunk = 500
	for start := 0; start < len(ids); start += chunk {
		batch := ids[start:min(start+chunk, len(ids))]
		in := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		for _, stmt := range stmts {
			if _, err := a.db.ExecContext(ctx, fmt.Sprintf(stmt, in), args...); err != nil {
				return fmt.Errorf("sqlite %s: %w", name, err)
			}
		}
	}
	return nil
}

func (a *Adapter) WriteFile(ctx context.Context, f *model.File) (int64, error) {
	const q = `
		INSERT INTO sense_files (path, language, hash, symbols, indexed_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET
			language   = excluded.language,
			hash       = excluded.hash,
			symbols    = excluded.symbols,
			indexed_at = excluded.indexed_at
		RETURNING id`

	var id int64
	err := a.db.QueryRowContext(ctx, q,
		f.Path, f.Language, f.Hash, f.Symbols,
		f.IndexedAt.UTC().Format(time.RFC3339Nano),
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("sqlite WriteFile: %w", err)
	}
	return id, nil
}

// stampFilesChunk bounds each UPDATE's IN list under SQLite's variable limit.
const stampFilesChunk = 500

// StampFiles sets indexed_at to at for the given file IDs. A scan calls it
// for files it skipped because their content hash is unchanged, so a file
// whose mtime moved without its content (a fresh checkout, a git pull)
// stops reading as stale.
func (a *Adapter) StampFiles(ctx context.Context, ids []int64, at time.Time) error {
	stamp := at.UTC().Format(time.RFC3339Nano)
	for start := 0; start < len(ids); start += stampFilesChunk {
		end := min(start+stampFilesChunk, len(ids))
		chunk := ids[start:end]
		args := make([]any, 0, len(chunk)+1)
		args = append(args, stamp)
		for _, id := range chunk {
			args = append(args, id)
		}
		q := "UPDATE sense_files SET indexed_at = ? WHERE id IN (?" +
			strings.Repeat(",?", len(chunk)-1) + ")"
		if _, err := a.db.ExecContext(ctx, q, args...); err != nil {
			return fmt.Errorf("sqlite StampFiles: %w", err)
		}
	}
	return nil
}

func (a *Adapter) WriteSymbol(ctx context.Context, s *model.Symbol) (int64, error) {
	const q = `
		INSERT INTO sense_symbols
			(file_id, name, qualified, kind, visibility, receiver, parent_id,
			 line_start, line_end, docstring, complexity, snippet, name_parts)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(file_id, qualified) DO UPDATE SET
			name       = excluded.name,
			kind       = excluded.kind,
			visibility = excluded.visibility,
			receiver   = excluded.receiver,
			parent_id  = excluded.parent_id,
			line_start = excluded.line_start,
			line_end   = excluded.line_end,
			docstring  = excluded.docstring,
			complexity = excluded.complexity,
			snippet    = excluded.snippet,
			name_parts = excluded.name_parts
		RETURNING id`

	nameParts := symbolNameParts(s.Name, s.Qualified)
	var id int64
	err := a.db.QueryRowContext(ctx, q,
		s.FileID, s.Name, s.Qualified, string(s.Kind), s.Visibility, s.Receiver,
		nullableInt64(s.ParentID), s.LineStart, s.LineEnd,
		s.Docstring, nullableInt(s.Complexity), s.Snippet, nameParts,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("sqlite WriteSymbol: %w", err)
	}
	return id, nil
}

func symbolNameParts(name, qualified string) string {
	parts := Decompose(name)
	qParts := Decompose(qualified)
	if qParts != parts {
		parts = parts + " " + qParts
	}
	return parts
}

func (a *Adapter) WriteEdge(ctx context.Context, e *model.Edge) (int64, error) {
	var (
		id  int64
		err error
	)
	if e.SourceID != nil {
		const q = `
			INSERT INTO sense_edges (source_id, target_id, kind, file_id, line, confidence)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(source_id, target_id, kind, file_id) DO UPDATE SET
				line       = excluded.line,
				confidence = excluded.confidence
			RETURNING id`
		err = a.db.QueryRowContext(ctx, q,
			*e.SourceID, e.TargetID, string(e.Kind), e.FileID,
			nullableInt(e.Line), e.Confidence,
		).Scan(&id)
	} else {
		// File-level edge: source_id is NULL. No unique constraint
		// covers this case (SQLite treats NULLs as distinct), so use
		// a plain INSERT. Idempotency comes from DeleteParsedEdges,
		// which the scan runs for the changed files in the same
		// transaction, before their edges are written again.
		const q = `
			INSERT INTO sense_edges (source_id, target_id, kind, file_id, line, confidence)
			VALUES (NULL, ?, ?, ?, ?, ?)
			RETURNING id`
		err = a.db.QueryRowContext(ctx, q,
			e.TargetID, string(e.Kind), e.FileID,
			nullableInt(e.Line), e.Confidence,
		).Scan(&id)
	}
	if err != nil {
		return 0, fmt.Errorf("sqlite WriteEdge: %w", err)
	}
	return id, nil
}

// PrepareSymbolStmt returns a prepared statement for batch-writing
// symbols within a transaction. Use ExecSymbolStmt to bind parameters
// and scan the returned id. The caller must close the statement.
func (a *Adapter) PrepareSymbolStmt(ctx context.Context) (*sql.Stmt, error) {
	const q = `
		INSERT INTO sense_symbols
			(file_id, name, qualified, kind, visibility, receiver, parent_id,
			 line_start, line_end, docstring, complexity, snippet, name_parts)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(file_id, qualified) DO UPDATE SET
			name       = excluded.name,
			kind       = excluded.kind,
			visibility = excluded.visibility,
			receiver   = excluded.receiver,
			parent_id  = excluded.parent_id,
			line_start = excluded.line_start,
			line_end   = excluded.line_end,
			docstring  = excluded.docstring,
			complexity = excluded.complexity,
			snippet    = excluded.snippet,
			name_parts = excluded.name_parts
		RETURNING id`
	return a.db.PrepareContext(ctx, q)
}

// ExecSymbolStmt writes a symbol using a prepared statement from PrepareSymbolStmt.
func ExecSymbolStmt(ctx context.Context, stmt *sql.Stmt, s *model.Symbol) (int64, error) {
	nameParts := symbolNameParts(s.Name, s.Qualified)
	var id int64
	err := stmt.QueryRowContext(ctx,
		s.FileID, s.Name, s.Qualified, string(s.Kind), s.Visibility, s.Receiver,
		nullableInt64(s.ParentID), s.LineStart, s.LineEnd,
		s.Docstring, nullableInt(s.Complexity), s.Snippet, nameParts,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("sqlite WriteSymbol (prepared): %w", err)
	}
	return id, nil
}

// PrepareEdgeStmt returns a prepared statement for batch-writing edges
// with a non-nil source_id within a transaction. The caller must close
// the statement.
func (a *Adapter) PrepareEdgeStmt(ctx context.Context) (*sql.Stmt, error) {
	const q = `
		INSERT INTO sense_edges (source_id, target_id, kind, file_id, line, confidence)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(source_id, target_id, kind, file_id) DO UPDATE SET
			line       = excluded.line,
			confidence = excluded.confidence
		RETURNING id`
	return a.db.PrepareContext(ctx, q)
}

// ExecEdgeStmt writes an edge using a prepared statement and returns
// the row id. The statement must have been created by PrepareEdgeStmt.
// Only for edges with a non-nil SourceID.
func ExecEdgeStmt(ctx context.Context, stmt *sql.Stmt, e *model.Edge) (int64, error) {
	var id int64
	err := stmt.QueryRowContext(ctx,
		*e.SourceID, e.TargetID, string(e.Kind), e.FileID,
		nullableInt(e.Line), e.Confidence,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("sqlite WriteEdge (prepared): %w", err)
	}
	return id, nil
}

// UpdateSymbolParent sets a symbol's parent_id. Used by the scan layer's
// parent-link finalize pass; call inside a transaction when batching.
func (a *Adapter) UpdateSymbolParent(ctx context.Context, symbolID, parentID int64) error {
	_, err := a.db.ExecContext(ctx,
		"UPDATE sense_symbols SET parent_id = ? WHERE id = ?", parentID, symbolID)
	if err != nil {
		return fmt.Errorf("sqlite UpdateSymbolParent: %w", err)
	}
	return nil
}

// WriteMeta upserts a key-value pair into sense_meta.
func (a *Adapter) WriteMeta(ctx context.Context, key, value string) error {
	const q = `INSERT INTO sense_meta (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`
	_, err := a.db.ExecContext(ctx, q, key, value)
	if err != nil {
		return fmt.Errorf("sqlite WriteMeta: %w", err)
	}
	return nil
}

// DeleteMeta removes a key from sense_meta.
func (a *Adapter) DeleteMeta(ctx context.Context, key string) error {
	_, err := a.db.ExecContext(ctx, "DELETE FROM sense_meta WHERE key = ?", key)
	if err != nil {
		return fmt.Errorf("sqlite DeleteMeta: %w", err)
	}
	return nil
}

// nullableInt64 returns nil (mapped to SQL NULL) when p is nil, otherwise
// the dereferenced value. database/sql's driver converts a Go nil into a
// SQL NULL; a typed zero (e.g. int64(0)) becomes SQL 0.
func nullableInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}
