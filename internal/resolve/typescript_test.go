package resolve_test

import (
	"testing"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

// tsRefs: a typed receiver whose type is indexed but does not define the
// method (an interface whose members are not symbols, a class without it),
// plus an unrelated class that does - the leaf-fallback bait.
func tsRefs() []model.SymbolRef {
	return []model.SymbolRef{
		{ID: 1, Qualified: "IRepo", FileID: 10, Language: "typescript", Path: "src/repo.ts"},
		{ID: 2, Qualified: "Payments", FileID: 11, Language: "typescript", Path: "src/payments.ts"},
		{ID: 3, Qualified: "Other.find", FileID: 12, Language: "typescript", Path: "src/other.ts"},
		{ID: 4, Qualified: "Other.save", FileID: 12, Language: "typescript", Path: "src/other.ts"},
		{ID: 5, Qualified: "Payments.capture", FileID: 11, Language: "typescript", Path: "src/payments.ts"},
		{ID: 6, Qualified: "Orders.charge", FileID: 13, Language: "typescript", Path: "src/orders.ts"},
	}
}

func tsReq(target string) resolve.Request {
	return resolve.Request{
		Target:         target,
		Kind:           model.EdgeCalls,
		SourceFileID:   13,
		BaseConfidence: 1.0,
	}
}

// A typed receiver that misses its own type (and its ancestors) is a guess when
// it lands on another class's same-named method: it stays below the graph floor.
func TestTypeScriptTypedReceiverMissIsDemoted(t *testing.T) {
	ix := resolve.NewIndex(tsRefs())
	for _, target := range []string{"IRepo.find", "Payments.save"} {
		r, ok := ix.Resolve(tsReq(target))
		if ok && r.Confidence > 0.3 {
			t.Errorf("%s bound to ID %d at %v, want dropped or <= 0.3", target, r.SymbolID, r.Confidence)
		}
	}
	r, ok := ix.Resolve(tsReq("Payments.capture"))
	if !ok || r.SymbolID != 5 || r.Confidence != 1.0 {
		t.Errorf("Payments.capture = %+v ok=%v, want ID 5 at 1.0", r, ok)
	}
}
