package resolve_test

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

func rustRefs() []model.SymbolRef {
	return []model.SymbolRef{
		{ID: 1, Qualified: "AppState", FileID: 1, Language: "rust"},
		{ID: 2, Qualified: "OrderRepo", FileID: 2, Language: "rust"},
		{ID: 3, Qualified: "OrderRepo::insert", FileID: 2, Language: "rust"},
		{ID: 4, Qualified: "Runtime", FileID: 3, Language: "rust"},
		{ID: 5, Qualified: "DouyinApi::bind", FileID: 3, Language: "rust"},
		{ID: 6, Qualified: "Cache::insert", FileID: 4, Language: "rust"},
	}
}

func rustFields() map[string]map[string]string {
	return map[string]map[string]string{
		"AppState": {"orders": "OrderRepo", "runtime": "Runtime"},
		"Runtime":  {"douyin_api": "DouyinApi"},
	}
}

func chainRequest(target, chain string) resolve.Request {
	return resolve.Request{
		Target:          target,
		Kind:            model.EdgeCalls,
		SourceFileID:    9,
		SourceQualified: "create_order",
		BaseConfidence:  extract.ConfidenceConvention,
		FieldChain:      chain,
	}
}

func TestRustFieldChainBindsTheFieldsType(t *testing.T) {
	ix := resolve.NewIndex(rustRefs()).WithFieldTypes(rustFields())
	r, ok := ix.Resolve(chainRequest("app.orders.insert", "AppState.orders"))
	if !ok || r.SymbolID != 3 {
		t.Fatalf("got (%+v, %v), want OrderRepo::insert (id 3)", r, ok)
	}
	if r.Confidence != extract.ConfidenceConvention {
		t.Errorf("confidence = %v, want %v", r.Confidence, extract.ConfidenceConvention)
	}
}

func TestRustFieldChainWalksSeveralHops(t *testing.T) {
	ix := resolve.NewIndex(rustRefs()).WithFieldTypes(rustFields())
	r, ok := ix.Resolve(chainRequest("state.runtime.douyin_api.bind", "AppState.runtime.douyin_api"))
	if !ok || r.SymbolID != 5 {
		t.Fatalf("got (%+v, %v), want DouyinApi::bind (id 5)", r, ok)
	}
}

// A chain the table cannot walk keeps the surface text, so the edge resolves
// exactly as it did before chains existed (here: the leaf fallback, which has
// two same-named insert methods to pick from).
func TestRustUnwalkableChainKeepsSurfaceText(t *testing.T) {
	for _, chain := range []string{"AppState.missing", "Unknown.orders"} {
		withTable := resolve.NewIndex(rustRefs()).WithFieldTypes(rustFields())
		without := resolve.NewIndex(rustRefs())
		got, gotOK := withTable.Resolve(chainRequest("app.orders.insert", chain))
		want, wantOK := without.Resolve(chainRequest("app.orders.insert", ""))
		if got != want || gotOK != wantOK {
			t.Errorf("chain %q: got (%+v, %v), want legacy (%+v, %v)", chain, got, gotOK, want, wantOK)
		}
	}
}
