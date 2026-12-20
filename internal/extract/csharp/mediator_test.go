package csharp

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// A handler registers its message once per file and edges to its own Handle,
// spelled with the file-scoped namespace, since no scope qualifies a synthetic.
func TestHandlerRegistersItsMessage(t *testing.T) {
	em := mustRun(t, `namespace Shop.Handlers;

public class PlaceOrderHandler : IRequestHandler<Messages.PlaceOrder, bool>, IDisposable
{
    public Task<bool> Handle(Messages.PlaceOrder r, CancellationToken ct) => Task.FromResult(true);
}

public class PlaceOrderAudit : Grand.Mediator.IRequestHandler<PlaceOrder>
{
    public Task Handle(PlaceOrder r, CancellationToken ct) => Task.CompletedTask;
}
`)
	e := em.edge(t, model.EdgeCalls, "mediator:PlaceOrder", "Shop.Handlers.PlaceOrderHandler.Handle")
	if e.Confidence != extract.ConfidenceConvention {
		t.Errorf("handler edge at %v, want %v", e.Confidence, extract.ConfidenceConvention)
	}
	em.edge(t, model.EdgeCalls, "mediator:PlaceOrder", "Shop.Handlers.PlaceOrderAudit.Handle")
	var syms int
	for _, s := range em.symbols {
		if s.Qualified == "mediator:PlaceOrder" {
			syms++
		}
	}
	if syms != 1 {
		t.Errorf("mediator:PlaceOrder emitted %d times in one file, want 1", syms)
	}
}

// Only a closed handler base registers: an open generic handler, a
// non-generic base and an unrelated generic base register nothing.
func TestNonHandlerBasesRegisterNothing(t *testing.T) {
	em := mustRun(t, `public class Logging<TReq> : IRequestHandler<TReq, bool> {}
public class Repo : Base, IRepository<Order>, System.IDisposable {}
`)
	for _, e := range em.edges {
		if e.SourceQualified == "mediator:TReq" || e.SourceQualified == "mediator:Order" {
			t.Errorf("unexpected handler edge %v", e)
		}
	}
	if len(em.symbols) != 0 {
		t.Errorf("symbols = %v, want none", em.symbols)
	}
}

// A literal Send or Publish, named argument or not, edges to the message's
// mediator symbol; a variable, a call with no arguments, a bare Send and any
// other method do not.
func TestLiteralSendReachesTheMessage(t *testing.T) {
	em := mustRun(t, `public class C
{
    public async Task Run(PlaceOrder cmd)
    {
        await _mediator.Send(new Messages.PlaceOrder());
        await _mediator.Publish<OrderPlaced>(new OrderPlaced { });
        await _mediator.Send(request: new Named());
        await _mediator.Send(cmd);
        await _mediator.Send();
        Send(new Ignored());
        _list.Add(new Item());
    }
}
`)
	e := em.edge(t, model.EdgeCalls, "C.Run", "mediator:PlaceOrder")
	if e.Confidence != extract.ConfidenceConvention {
		t.Errorf("send edge at %v, want %v", e.Confidence, extract.ConfidenceConvention)
	}
	em.edge(t, model.EdgeCalls, "C.Run", "mediator:OrderPlaced")
	em.edge(t, model.EdgeCalls, "C.Run", "mediator:Named") // a named argument
	for _, e := range em.edges {
		if e.TargetQualified == "mediator:Ignored" || e.TargetQualified == "mediator:Item" || e.TargetQualified == "mediator:cmd" {
			t.Errorf("unexpected send edge %v", e)
		}
	}
}

// An emitter error stops the walk at either end of the mediator chain.
func TestMediatorEmitErrorsStopTheWalk(t *testing.T) {
	for _, src := range []string{
		`public class H : IRequestHandler<M, bool> {}`,
		`public class C { void Run() { _m.Send(new M()); } }`,
	} {
		w := &walker{source: []byte(src), emit: failing{}, synthetics: map[string]bool{}}
		if err := w.walk(parse(t, src).RootNode(), nil, nil); err == nil {
			t.Errorf("%s: error swallowed", src)
		}
	}
}
