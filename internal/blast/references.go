package blast

import (
	"context"
	"database/sql"
	"maps"
	"slices"

	"github.com/luuuc/sense/internal/model"
)

// onlyReferences returns which of the direct callers reach a Swift, Java,
// Go, TypeScript, JavaScript or Svelte subject, or a member of it, by `references` edges
// alone, so that a weak property, a repository of an entity, or a function
// passed on, is not reported as a call.
// Best-effort, like the other advisory lookups: on a failed query it marks
// nothing.
func (s *bfsState) onlyReferences(ctx context.Context, db *sql.DB, subject model.Symbol, seedIDs, directIDs []int64) map[int64]bool {
	if !inLanguage(ctx, db, subject, "swift", "dart", "java", "go", "typescript", "tsx", "javascript", "svelte", "vue") {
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

// inLanguage reports whether s is written in one of the languages.
func inLanguage(ctx context.Context, db *sql.DB, s model.Symbol, languages ...string) bool {
	var language string
	err := db.QueryRowContext(ctx, `SELECT language FROM sense_files WHERE id = ?`, s.FileID).Scan(&language)
	return err == nil && slices.Contains(languages, language)
}
