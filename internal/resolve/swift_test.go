package resolve_test

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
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

// Order adopts Payable twice over, through two protocols, and shares its name
// with a Go type. Neither keeps its stored `total` from being its own.
func TestSwiftOwnPropertyBehindTwoPathsToOneProtocol(t *testing.T) {
	ref := func(id int64, qualified string, kind model.SymbolKind) model.SymbolRef {
		return model.SymbolRef{ID: id, Qualified: qualified, Kind: kind, FileID: 1, Language: "swift", Path: "Order.swift"}
	}
	total := ref(3, "Payable.total", model.KindMethod)
	total.Receiver = extract.ReceiverRequirement
	ix := resolve.NewIndex([]model.SymbolRef{
		{ID: 1, Qualified: "Order", Kind: model.KindInterface, FileID: 2, Language: "go", Path: "order.go"},
		ref(2, "Order", model.KindClass), total, ref(4, "Order.pay", model.KindMethod),
	}).WithInheritance(map[string][]string{
		"Order": {"Card", "Cash"}, "Card": {"Payable"}, "Cash": {"Payable"},
	})
	r, ok := ix.Resolve(resolve.Request{
		Target: "total", Kind: model.EdgeReferences, SourceFileID: 1,
		SourceQualified: "Order.pay", SourceParentQualified: "Order", BaseConfidence: 1,
	})
	if ok {
		t.Errorf("bound to symbol %d, want nothing", r.SymbolID)
	}
}
