package kotlin

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

const receivers = `
class OrderController(private val orders: OrderService) {
    fun place() {
        val order = load()             // no type witness
        orders.place(order)            // typed property: full confidence
        order.recalculate()            // untyped local: decision 0003
        order.lines.validate()         // chain rooted in a local
        order.let { it }               // common name on an untyped receiver
        this.audit()                   // the class's own method
        this.helper.audit()            // this.x the class does not declare
        OrderMath.round(order)         // PascalCase root: a type or object
        super.toString()               // the superclass
        builder().build()              // a call result
        audit()                        // no receiver
    }
}
`

func confidenceOf(t *testing.T, em *rec, target string) float64 {
	t.Helper()
	return em.edge(t, model.EdgeCalls, "OrderController.place", target).Confidence
}

// Decision 0003 for Kotlin: a call whose receiver carries no type witness is
// a bare-name guess. It binds below blast's floor, and a common name is not
// emitted at all; a typed or PascalCase receiver keeps full confidence.
func TestUntypedReceiverFollowsTheConfidenceLaw(t *testing.T) {
	em := mustRun(t, receivers)
	for _, target := range []string{"OrderService.place", "OrderMath.round", "super.toString", "audit"} {
		if got := confidenceOf(t, em, target); got != extract.ConfidenceStatic {
			t.Errorf("%s confidence = %v, want %v", target, got, extract.ConfidenceStatic)
		}
	}
	for _, target := range []string{"order.recalculate", "order.lines.validate", "this.helper.audit", "builder().build"} {
		if got := confidenceOf(t, em, target); got != extract.ConfidenceNameCollision {
			t.Errorf("%s confidence = %v, want %v", target, got, extract.ConfidenceNameCollision)
		}
	}
	if em.hasEdgeTarget("this.audit") {
		t.Error("this.audit kept its receiver: it is the bare call audit")
	}
	if em.hasEdgeTarget("order.let") {
		t.Error("common name on an untyped receiver was emitted: order.let")
	}
}

// A receiver missing from the tree (error recovery) gives no reason to demote
// the call.
func TestMissingReceiverIsNotUntyped(t *testing.T) {
	if untypedReceiver(nil, nil) {
		t.Error("a nil receiver was treated as untyped")
	}
}
