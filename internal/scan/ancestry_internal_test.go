package scan

import (
	"reflect"
	"testing"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

func TestBuildAncestry(t *testing.T) {
	t.Parallel()
	class := func(id, file int64, name string) model.SymbolRef {
		return model.SymbolRef{ID: id, FileID: file, Qualified: name, Kind: model.KindClass, Language: "ruby", Path: []string{"", "a.rb", "b.rb", "c.rb"}[file]}
	}
	refs := []model.SymbolRef{
		class(1, 1, "Base"), class(2, 1, "OtherBase"), class(3, 1, "Shop::Crate"),
		class(4, 2, "Sub"), class(5, 2, "Shop::Rush"), class(6, 3, "Sub"),
	}
	h := &harness{
		pendingEdges: []pendingEdge{
			// Sub is opened in two files with different superclasses. This scan
			// read c.rb; b.rb comes before it, from the index.
			{FileID: 3, SourceQualified: "Sub", TargetName: "OtherBase", Kind: model.EdgeInherits, Confidence: 1},
			// The base goes by its full name.
			{FileID: 2, SourceQualified: "Shop::Rush", SourceParentQualified: "Shop", TargetName: "Crate", Kind: model.EdgeInherits, Confidence: 1},
			// Bases outside the repo, other kinds and empty ends are left out.
			{FileID: 2, SourceQualified: "Sub", TargetName: "ActiveRecord::Base", Kind: model.EdgeInherits, Confidence: 1},
			{FileID: 2, SourceQualified: "Sub", TargetName: "Mixin", Kind: model.EdgeIncludes},
			{FileID: 2, SourceQualified: "", TargetName: "Base", Kind: model.EdgeInherits, Confidence: 1},
			{FileID: 2, SourceQualified: "Sub3", TargetName: "", Kind: model.EdgeInherits},
		},
	}

	got := h.buildAncestry(resolve.NewIndex(refs), refs, nil, []baseLink{{child: "Sub", base: "Base", path: "b.rb"}})
	want := map[string][]string{
		"Sub":        {"Base", "OtherBase"},
		"Shop::Rush": {"Shop::Crate"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("buildAncestry() = %#v, want %#v", got, want)
	}
}
