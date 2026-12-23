package resolve_test

import (
	"testing"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

// A small app: Shop declares its own Cart, hiding the top-level one.
func swiftIndex() *resolve.Index {
	ref := func(id int64, qualified string, kind model.SymbolKind) model.SymbolRef {
		return model.SymbolRef{ID: id, Qualified: qualified, Kind: kind, FileID: 1, Language: "swift", Path: "Shop.swift"}
	}
	return resolve.NewIndex([]model.SymbolRef{
		ref(1, "Shop", model.KindClass), ref(2, "Shop.Cart", model.KindClass),
		ref(3, "Shop.Cart.add", model.KindMethod), ref(4, "Cart", model.KindClass),
		ref(5, "Cart.add", model.KindMethod), ref(6, "Shop.run", model.KindMethod),
		ref(7, "Cart.save", model.KindMethod), ref(8, "Cart.archive", model.KindMethod),
	}).WithFieldTypes(map[string]map[string]string{
		"Shop":      {"cart": "Cart", "session": "URLSession"},
		"Shop.Cart": {"current": "Cart"},
	})
}

func TestSwiftFieldChains(t *testing.T) {
	for _, tc := range []struct {
		name, chain, target string
		kind                model.EdgeKind
		want                int64
		conf                float64
	}{
		{"the type as its holder's scope sees it", "Shop.cart", "add", model.EdgeCalls, 3, 1},
		{"a value of a nested type", "Shop.Cart.current", "add", model.EdgeCalls, 3, 1},
		{"an unknown field is a guess", "Shop.other", "archive", model.EdgeCalls, 8, 0.3},
		{"an outside type is a guess", "Shop.session", "archive", model.EdgeCalls, 8, 0.3},
		{"a guess at a common name is refused", "Shop.other", "save", model.EdgeCalls, 0, 0},
		{"a read is never a guess", "Shop.other", "archive", model.EdgeReferences, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, ok := swiftIndex().Resolve(resolve.Request{
				Target: tc.target, FieldChain: tc.chain, Kind: tc.kind, SourceFileID: 1,
				SourceQualified: "Shop.run", SourceParentQualified: "Shop", BaseConfidence: 1,
			})
			if ok != (tc.want != 0) || r.SymbolID != tc.want || (ok && r.Confidence != tc.conf) {
				t.Errorf("got (%d, %v, %v), want (%d, %v)", r.SymbolID, r.Confidence, ok, tc.want, tc.conf)
			}
		})
	}
}
