package scan

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

// TestPickParent pins the resolution rule: same file beats same directory,
// same directory beats nothing, cross-directory never binds, and within a
// tier the smallest (path, line, id) wins — independent of candidate order.
func TestPickParent(t *testing.T) {
	t.Parallel()
	pending := pendingParent{SymbolID: 99, ParentQualified: "mvcc.Store", FileID: 10, Dir: "server/mvcc"}

	sameFile := sqlite.ContainerRef{ID: 1, Qualified: "mvcc.Store", FileID: 10, Path: "server/mvcc/kvstore.go", Line: 40}
	sameDirA := sqlite.ContainerRef{ID: 2, Qualified: "mvcc.Store", FileID: 11, Path: "server/mvcc/a_store.go", Line: 12}
	sameDirB := sqlite.ContainerRef{ID: 3, Qualified: "mvcc.Store", FileID: 12, Path: "server/mvcc/b_store.go", Line: 5}
	sameDirALater := sqlite.ContainerRef{ID: 4, Qualified: "mvcc.Store", FileID: 13, Path: "server/mvcc/a_store.go", Line: 30}
	crossDir := sqlite.ContainerRef{ID: 5, Qualified: "mvcc.Store", FileID: 20, Path: "tools/mvcc/store.go", Line: 3}

	cases := []struct {
		name       string
		candidates []sqlite.ContainerRef
		wantID     int64
		wantOK     bool
	}{
		{"no candidates", nil, 0, false},
		{"cross-directory never binds", []sqlite.ContainerRef{crossDir}, 0, false},
		{"same file wins over same dir", []sqlite.ContainerRef{sameDirA, sameFile, crossDir}, 1, true},
		{"same dir wins over cross dir", []sqlite.ContainerRef{crossDir, sameDirB}, 3, true},
		{"same dir: smallest path wins", []sqlite.ContainerRef{sameDirB, sameDirA}, 2, true},
		{"same path: smallest line wins", []sqlite.ContainerRef{sameDirALater, sameDirA}, 2, true},
		{"order independence", []sqlite.ContainerRef{crossDir, sameDirALater, sameDirB, sameDirA}, 2, true},
		{"order independence reversed", []sqlite.ContainerRef{sameDirA, sameDirB, sameDirALater, crossDir}, 2, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, ok := pickParent(pending, tc.candidates)
			if ok != tc.wantOK || id != tc.wantID {
				t.Errorf("pickParent = (%d, %v), want (%d, %v)", id, ok, tc.wantID, tc.wantOK)
			}
		})
	}
}

// Two containers on one line are ordered by name, whatever their ids.
func TestLessContainerRefTotalOrder(t *testing.T) {
	t.Parallel()
	a := &sqlite.ContainerRef{ID: 9, Qualified: "A", Path: "x/a.go", Line: 3}
	b := &sqlite.ContainerRef{ID: 7, Qualified: "B", Path: "x/a.go", Line: 3}
	if !lessContainerRef(a, b) || lessContainerRef(b, a) {
		t.Errorf("name tiebreak not a strict total order")
	}
}

// errInjectedContainers is the sentinel the fault store below returns.
var errInjectedContainers = errors.New("injected ContainerRefs failure")

// faultContainerStore embeds the real adapter and fails exactly one named
// method, ContainerRefs — the seam substitution that drives the parent
// pass's error branch in writeLinks (rollback_internal_test.go sets
// the pattern).
type faultContainerStore struct {
	*sqlite.Adapter
}

func (f *faultContainerStore) ContainerRefs(_ context.Context) ([]sqlite.ContainerRef, error) {
	return nil, errInjectedContainers
}

// A Swift extension names a type anywhere in its module: the nearest
// directory wins, and a tie (one type per platform target) links nothing.
func TestPickParentForASwiftExtension(t *testing.T) {
	t.Parallel()
	ref := func(id int64, path string) sqlite.ContainerRef {
		return sqlite.ContainerRef{ID: id, FileID: id, Qualified: "Shop", Path: path}
	}
	p := pendingParent{ParentQualified: "Shop", FileID: 99, Dir: "ios/App/Views", AnyDir: true}
	for _, tc := range []struct {
		name       string
		candidates []sqlite.ContainerRef
		wantID     int64
		wantOK     bool
	}{
		{"none", nil, 0, false},
		{"only one, far away", []sqlite.ContainerRef{ref(1, "Shared/Shop.swift")}, 1, true},
		{"nearest wins", []sqlite.ContainerRef{ref(1, "macos/App/Shop.swift"), ref(2, "ios/Shop.swift")}, 2, true},
		{"nearest wins in any order", []sqlite.ContainerRef{ref(2, "ios/Shop.swift"), ref(1, "macos/App/Shop.swift")}, 2, true},
		{"tie", []sqlite.ContainerRef{ref(1, "macos/Shop.swift"), ref(2, "tvos/Shop.swift")}, 0, false},
		{"same directory beats nearest", []sqlite.ContainerRef{ref(1, "ios/App/Shop.swift"), ref(2, "ios/App/Views/Shop.swift")}, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, ok := pickParent(p, tc.candidates)
			if id != tc.wantID || ok != tc.wantOK {
				t.Errorf("pickParent = (%d, %v), want (%d, %v)", id, ok, tc.wantID, tc.wantOK)
			}
		})
	}
}

// TestDeriveIncrementalParentLinkError pins the incremental pipeline's
// error wrap: a failing container load surfaces as a resolve-parent-links
// error instead of being swallowed.
func TestDeriveIncrementalParentLinkError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	adapter := openIndex(t, dir)
	t.Cleanup(func() { _ = adapter.Close() })

	h := &harness{
		ctx:       context.Background(),
		idx:       &faultContainerStore{Adapter: adapter},
		out:       io.Discard,
		warn:      io.Discard,
		progress:  newProgress(io.Discard, true),
		collector: newWarningCollector(),
		seenPaths: map[string]bool{},
		pendingParents: []pendingParent{
			{SymbolID: 1, ParentQualified: "mvcc.Store", FileID: 1, Dir: "server"},
		},
	}

	var phases PhaseTiming
	err := h.writeLinks(false, &phases)
	if err == nil || !errors.Is(err, errInjectedContainers) {
		t.Fatalf("writeLinks error = %v, want wrapped injected ContainerRefs failure", err)
	}
}

// errInjectedSymbolRefs drives the naming pass's error branch after the
// parent pass succeeds, pinning writeLinks's downstream wrap. Without
// pending edges, naming is the only pass that loads the symbols.
var errInjectedSymbolRefs = errors.New("injected SymbolRefs failure")

type faultSymbolRefsStore struct {
	*sqlite.Adapter
}

func (f *faultSymbolRefsStore) SymbolRefs(context.Context) ([]model.SymbolRef, error) {
	return nil, errInjectedSymbolRefs
}

func TestDeriveIncrementalNamingError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	adapter := openIndex(t, dir)
	t.Cleanup(func() { _ = adapter.Close() })

	h := &harness{
		ctx:       context.Background(),
		idx:       &faultSymbolRefsStore{Adapter: adapter},
		out:       io.Discard,
		warn:      io.Discard,
		progress:  newProgress(io.Discard, true),
		collector: newWarningCollector(),
		seenPaths: map[string]bool{},
	}

	var phases PhaseTiming
	err := h.writeLinks(false, &phases)
	if err == nil || !errors.Is(err, errInjectedSymbolRefs) {
		t.Fatalf("writeLinks error = %v, want wrapped injected symbol-load failure", err)
	}
}

// An extension's edges need the type it extends before they are written.
func TestResolvePhaseFailsWhenExtendedTypesCannotLoad(t *testing.T) {
	t.Parallel()
	h := &harness{
		ctx: context.Background(), idx: &faultContainerStore{},
		indexedFiles: []indexedFile{{ID: 1, Path: "Shop+Codable.swift", Language: "swift"}},
		pendingEdges: []pendingEdge{{FileID: 1, SourceQualified: "Shop", TargetName: "Codable", Kind: model.EdgeInherits}},
	}
	if err := h.resolvePhase(); !errors.Is(err, errInjectedContainers) {
		t.Errorf("err = %v, want the store's", err)
	}
}
