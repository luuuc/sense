package scan

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/model"
)

// A persisted composes edge points at its field's declaration line; the name is
// read back from there, and anything that is not a field declaration gives "".
func TestRustFieldAtReadsTheDeclarationLine(t *testing.T) {
	root := t.TempDir()
	src := "pub struct AppState {\n    pub(crate) orders: Arc<dyn OrderRepo>,\n    #[serde(skip)]\n}\n"
	if err := os.WriteFile(filepath.Join(root, "state.rs"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	h := &harness{root: root}
	holder := model.SymbolRef{FileID: 1, Path: "state.rs"}
	cache := map[int64][]string{}
	for line, want := range map[int]string{2: "orders", 3: "", 0: "", 99: ""} {
		if got := h.rustFieldAt(cache, holder, line); got != want {
			t.Errorf("line %d: got %q, want %q", line, got, want)
		}
	}
	gone := model.SymbolRef{FileID: 2, Path: "deleted.rs"}
	if got := h.rustFieldAt(cache, gone, 1); got != "" {
		t.Errorf("unreadable file gave %q, want \"\"", got)
	}
}
