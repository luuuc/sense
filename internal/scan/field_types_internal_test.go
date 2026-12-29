package scan

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

// A persisted composes edge points at its field's declaration line; the name is
// read back from there, and anything that is not a field declaration gives "".
func TestRustFieldAtReadsTheDeclarationLine(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := "pub struct AppState {\n    pub(crate) orders: Arc<dyn OrderRepo>,\n    #[serde(skip)]\n}\n"
	if err := os.WriteFile(filepath.Join(root, "state.rs"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	h := &harness{root: root}
	holder := model.SymbolRef{FileID: 1, Path: "state.rs", Language: "rust"}
	cache := map[int64][]string{}
	for line, want := range map[int]string{2: "orders", 3: "", 0: "", 99: ""} {
		if got := h.fieldAt(cache, holder, line); got != want {
			t.Errorf("line %d: got %q, want %q", line, got, want)
		}
	}
	gone := model.SymbolRef{FileID: 2, Path: "deleted.rs", Language: "rust"}
	if got := h.fieldAt(cache, gone, 1); got != "" {
		t.Errorf("unreadable file gave %q, want \"\"", got)
	}
}

func TestSwiftFieldDeclarations(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]string{
		"  let repo: Repo": "repo",
		"  @StateObject private var model = OrdersModel()":        "model",
		"  @Published public private(set) weak var x: Repo?":      "x",
		"  static let `default`: Repo":                            "default",
		"  @Environment(\\.locale) var locale: Repo // var other": "locale",
		"  case order(Order)":                                     "",
	} {
		got := ""
		if m := fieldDecls["swift"].FindStringSubmatch(line); m != nil {
			got = m[1]
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", line, got, want)
		}
	}
}

// failKindStore fails the load of one kind of edge.
type failKindStore struct {
	indexStore
	kind model.EdgeKind
}

func (s failKindStore) EdgesOfKind(_ context.Context, kind model.EdgeKind) ([]model.Edge, error) {
	if kind == s.kind {
		return nil, errors.New("boom")
	}
	return nil, nil
}

// Without the stored fields a rescan would bind fewer calls than a fresh scan,
// so failing to load them fails the pass.
func TestFieldTableNeedsTheStoredFields(t *testing.T) {
	t.Parallel()
	for _, kind := range []model.EdgeKind{model.EdgeComposes, model.EdgeReferences} {
		h := &harness{
			ctx: context.Background(), idx: failKindStore{kind: kind},
			indexedFiles: []indexedFile{{ID: 1, Path: "a.swift", Language: "swift"}},
			pendingEdges: []pendingEdge{{FieldChain: "Cart.repo"}},
		}
		if _, err := h.buildFieldTypes(nil, resolve.NewIndex(nil)); err == nil {
			t.Errorf("%s: the load failure was swallowed", kind)
		}
	}
}
