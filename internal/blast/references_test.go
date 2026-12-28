package blast_test

import (
	"maps"
	"testing"

	"github.com/luuuc/sense/internal/model"
)

// A caller that both reads and calls is a caller, and so is one that calls a
// member. Another language's references keep the wording they had.
func TestReferencesAreToldFromCalls(t *testing.T) {
	for _, language := range []string{"swift", "java", "go", "typescript", "tsx", "javascript", "python"} {
		t.Run(language, func(t *testing.T) {
			fix := newFixtureDB(t)
			store := fix.addSymbol(t, "Store")
			save := fix.addSymbolWith(t, "save", model.KindMethod, &store)
			weak, both, member := fix.addSymbol(t, "WeakModel"), fix.addSymbol(t, "Both"), fix.addSymbol(t, "Saver")
			fix.addEdge(t, weak, store, model.EdgeReferences, 1)
			fix.addEdge(t, both, store, model.EdgeReferences, 1)
			fix.addEdge(t, both, save, model.EdgeCalls, 1)
			fix.addEdge(t, member, save, model.EdgeCalls, 1)
			if _, err := fix.db.Exec(`UPDATE sense_files SET language = ?`, language); err != nil {
				t.Fatal(err)
			}
			res := computeRetention(t, fix, store)
			if len(res.DirectCallers) != 3 {
				t.Fatalf("%d direct callers, want 3", len(res.DirectCallers))
			}
			want := map[int64]bool{}
			if language != "python" {
				want[weak] = true
			}
			if !maps.Equal(res.DirectReferences, want) {
				t.Errorf("references = %v, want %v", res.DirectReferences, want)
			}
		})
	}
}
