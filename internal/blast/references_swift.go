package blast

import (
	"context"
	"database/sql"
	"maps"

	"github.com/luuuc/sense/internal/model"
)

// swiftReferences returns which of the direct callers reach a Swift subject,
// or a member of it, by `references` edges alone, so that a weak property is
// not reported as a call. Best-effort, like the other advisory lookups: on a
// failed query it marks nothing.
func (s *bfsState) swiftReferences(ctx context.Context, db *sql.DB, subject model.Symbol, seedIDs, directIDs []int64) map[int64]bool {
	if !inSwiftFile(ctx, db, subject) {
		return nil
	}
	targets := maps.Clone(s.childSet)
	for _, id := range seedIDs {
		targets[id] = struct{}{}
	}
	calls := map[int64]bool{}
	pairs, err := queryHolderPairs(ctx, db, sortedIDSet(targets), func(placeholders string) string {
		return `SELECT DISTINCT e.source_id, e.target_id FROM sense_edges e
		        WHERE e.target_id IN (` + placeholders + `)
		          AND e.kind = 'calls' AND e.source_id IS NOT NULL`
	})
	if err != nil {
		return nil
	}
	for _, p := range pairs {
		calls[p.source] = true
	}
	out := map[int64]bool{}
	for _, id := range directIDs {
		if s.visitedKind[id] == string(model.EdgeReferences) && !calls[id] {
			out[id] = true
		}
	}
	return out
}

func inSwiftFile(ctx context.Context, db *sql.DB, s model.Symbol) bool {
	var language string
	err := db.QueryRowContext(ctx, `SELECT language FROM sense_files WHERE id = ?`, s.FileID).Scan(&language)
	return err == nil && language == "swift"
}
