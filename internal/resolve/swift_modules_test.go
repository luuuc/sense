package resolve_test

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

// Which declaration a name written in one file reaches, by where both sit.
func TestSwiftVisibility(t *testing.T) {
	const root, nested, loose, other = 1, 2, 3, 4
	paths := map[int64]string{
		root:   "Sources/Core/Order.swift",
		nested: "Packages/Kit/Sources/Kit/Cart.swift",
		loose:  "Packages/Kit/Extra/Loose.swift", // in the package, under no target
		other:  "Packages/Kit/Sources/Other/Use.swift",
	}
	ref := func(id int64, qualified string, kind model.SymbolKind) model.SymbolRef {
		return model.SymbolRef{ID: id, Qualified: qualified, Kind: kind, FileID: id, Language: "swift", Path: paths[id]}
	}
	refs := []model.SymbolRef{
		ref(root, "Order", model.KindClass), ref(nested, "List", model.KindClass), ref(loose, "Loose", model.KindClass),
	}
	packages := []resolve.SwiftPackage{{Dir: "."}, {Dir: "Packages/Kit"}}
	imports := func(names ...string) map[string]bool {
		m := map[string]bool{}
		for _, n := range names {
			m[n] = true
		}
		return m
	}
	for _, tc := range []struct {
		name    string
		file    int64
		imports map[string]bool
		target  string
		want    int64
	}{
		{"same module", root, nil, "Order", root},
		{"not imported", other, nil, "Order", 0},
		{"imported", other, imports("Core"), "Order", root},
		{"the innermost package names the module", other, imports("Kit"), "List", nested},
		{"SwiftUI's own name", other, imports("Kit", "SwiftUI"), "List", 0},
		{"SwiftUI's name with its module", other, imports("Kit", "SwiftUI"), "Kit.List", nested},
		{"SwiftUI's name in the module declaring it", nested, imports("SwiftUI"), "List", nested},
		{"a file under no target is not ruled out", other, nil, "Loose", loose},
		{"nor is anything ruled out for it", loose, nil, "List", nested},
		{"a module import has no symbol", other, imports("Kit"), "import List", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix := resolve.NewIndex(refs).WithSwift(map[int64]resolve.SwiftFile{
				tc.file: {Path: paths[tc.file], Imports: tc.imports},
			}, packages)
			req := resolve.Request{Target: tc.target, Kind: model.EdgeCalls, SourceFileID: tc.file, BaseConfidence: extract.ConfidenceStatic}
			if tc.target == "import List" {
				req.Target, req.Kind = "List", model.EdgeImports
			}
			r, ok := ix.Resolve(req)
			if ok != (tc.want != 0) || r.SymbolID != tc.want {
				t.Errorf("got (%d, %v), want %d", r.SymbolID, ok, tc.want)
			}
		})
	}
}
