package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
)

// PrepareEmbeddingTextStmt returns a prepared statement that records the text
// an embedding was made from: symbol id, hash of the text, outside links.
func (a *Adapter) PrepareEmbeddingTextStmt(ctx context.Context) (*sql.Stmt, error) {
	return a.db.PrepareContext(ctx, `INSERT INTO sense_embedding_texts (symbol_id, hash, outside)
		VALUES (?, ?, ?)
		ON CONFLICT(symbol_id) DO UPDATE SET hash = excluded.hash, outside = excluded.outside`)
}

// EmbeddedTexts returns the hash of the text behind each embedding of the given
// files, by symbol id. It is empty for one written by an older version.
func (a *Adapter) EmbeddedTexts(ctx context.Context, fileIDs []int64) (map[int64]string, error) {
	out := map[int64]string{}
	err := a.queryIDChunks(ctx, "EmbeddedTexts", fileIDs, func(in string) string {
		return `SELECT e.symbol_id, COALESCE(t.hash, '') FROM sense_symbols s
			JOIN sense_embeddings e ON e.symbol_id = s.id
			LEFT JOIN sense_embedding_texts t ON t.symbol_id = s.id
			WHERE s.file_id IN (` + in + `)`
	}, func(rows *sql.Rows) error {
		var id int64
		var hash string
		if err := rows.Scan(&id, &hash); err != nil {
			return err
		}
		out[id] = hash
		return nil
	})
	return out, err
}

// DeleteEmbeddings deletes the embeddings of the given symbols, which leaves
// them pending.
func (a *Adapter) DeleteEmbeddings(ctx context.Context, symbolIDs []int64) error {
	return a.execIDChunks(ctx, "DeleteEmbeddings", symbolIDs, `DELETE FROM sense_embeddings WHERE symbol_id IN (%s)`)
}

// OutsideLinks sums up, per symbol, the links its embedded text lists though
// its own file does not decide on them: who includes a module, and what the
// naming, macro and interface passes derive, which have no line. Two sums are
// equal when the links have the same kinds and names, in any order.
func (a *Adapter) OutsideLinks(ctx context.Context) (map[int64]int64, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT l.id, l.kind, n.name FROM (
			SELECT target_id AS id, source_id AS other, kind FROM sense_edges WHERE kind = 'includes'
			UNION ALL
			SELECT source_id, target_id, kind FROM sense_edges
			WHERE line IS NULL AND kind IN ('calls', 'composes', 'inherits')
		) l JOIN sense_symbols n ON n.id = l.other WHERE l.id IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("sqlite OutsideLinks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]int64{}
	for rows.Next() {
		var id int64
		var kind, name string
		if err := rows.Scan(&id, &kind, &name); err != nil {
			return nil, fmt.Errorf("sqlite OutsideLinks: %w", err)
		}
		h := fnv.New64a()
		_, _ = h.Write([]byte(kind + " " + name))
		out[id] += int64(h.Sum64()) //nolint:gosec // a checksum: wrapping around is fine
	}
	return out, rows.Err()
}

// FilesWithNewOutsideLinks returns the files of the embedded symbols whose
// outside links differ from those their text was made with.
func (a *Adapter) FilesWithNewOutsideLinks(ctx context.Context) ([]int64, error) {
	differ, err := a.OutsideLinks(ctx)
	if err != nil {
		return nil, err
	}
	recorded, err := a.db.QueryContext(ctx, `SELECT symbol_id, outside FROM sense_embedding_texts WHERE outside <> 0`)
	if err != nil {
		return nil, fmt.Errorf("sqlite FilesWithNewOutsideLinks: %w", err)
	}
	defer func() { _ = recorded.Close() }()
	for recorded.Next() {
		var id, outside int64
		if err := recorded.Scan(&id, &outside); err != nil {
			return nil, fmt.Errorf("sqlite FilesWithNewOutsideLinks: %w", err)
		}
		if differ[id] == outside {
			delete(differ, id)
		} else if _, ok := differ[id]; !ok {
			differ[id] = 0
		}
	}
	if err := recorded.Err(); err != nil {
		return nil, fmt.Errorf("sqlite FilesWithNewOutsideLinks: %w", err)
	}
	files := map[int64]bool{}
	err = a.queryIDChunks(ctx, "FilesWithNewOutsideLinks", slices.Collect(maps.Keys(differ)), func(in string) string {
		return `SELECT DISTINCT s.file_id FROM sense_symbols s
			JOIN sense_embedding_texts t ON t.symbol_id = s.id WHERE s.id IN (` + in + `)`
	}, func(rows *sql.Rows) error {
		var id int64
		err := rows.Scan(&id)
		files[id] = true
		return err
	})
	return slices.Collect(maps.Keys(files)), err
}
