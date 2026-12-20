package csharp

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

const receivers = `
public class OrderController
{
    private readonly IOrderService _orders;

    public void Place()
    {
        var order = Load();            // a var local: no type witness
        var mediator = Resolve();
        _orders.Place(order);          // typed field: full confidence
        order.Recalculate();            // untyped local: decision 0003
        order.Lines.Validate();         // chain rooted in a local
        mediator.Send(order);           // common name on an untyped receiver
        this.Audit();                   // the class's own method
        this.helper.Audit();            // this.x the class does not declare
        OrderMath.Round(order);         // PascalCase root: a type
        base.Place(order);              // the base class
        GetBuilder().Build();           // a call result
        string.Join(",", order);        // a predefined type, common name
        Audit();                        // no receiver
    }
}
`

func confidenceOf(t *testing.T, em *rec, target string) float64 {
	t.Helper()
	return em.edge(t, model.EdgeCalls, "OrderController.Place", target).Confidence
}

// Decision 0003 for C#: a call whose receiver carries no type witness is a
// bare-name guess. It binds below blast's floor, and a common name is not
// emitted at all; a typed or PascalCase receiver keeps full confidence.
func TestUntypedReceiverFollowsTheConfidenceLaw(t *testing.T) {
	em := mustRun(t, receivers)
	for _, target := range []string{"IOrderService.Place", "this.Audit", "OrderMath.Round", "base.Place", "Audit"} {
		if got := confidenceOf(t, em, target); got != extract.ConfidenceStatic {
			t.Errorf("%s confidence = %v, want %v", target, got, extract.ConfidenceStatic)
		}
	}
	for _, target := range []string{"order.Recalculate", "order.Lines.Validate", "this.helper.Audit", "GetBuilder().Build"} {
		if got := confidenceOf(t, em, target); got != extract.ConfidenceNameCollision {
			t.Errorf("%s confidence = %v, want %v", target, got, extract.ConfidenceNameCollision)
		}
	}
	for _, target := range []string{"mediator.Send", "string.Join"} {
		if em.hasEdgeTarget(target) {
			t.Errorf("common name on an untyped receiver was emitted: %s", target)
		}
	}
}

// A receiver missing from the tree (error recovery) gives no reason to demote
// the call: the written text keeps its confidence, as before the law.
func TestMissingReceiverIsNotUntyped(t *testing.T) {
	if untypedReceiver(nil, nil) {
		t.Error("a nil receiver was treated as untyped")
	}
}
