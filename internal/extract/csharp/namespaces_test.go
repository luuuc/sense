package csharp

import (
	"errors"
	"reflect"
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// grandnode2's shape: a file-scoped namespace, then plain usings. Every
// declaration after `namespace X;` is a sibling of it in the grammar.
const fileScoped = `using Grand.Business.Core.Interfaces.Checkout.Orders;
using Grand.Domain.Orders;
using static System.Math;
using Json = System.Text.Json;
global using Grand.Mediator;

namespace Grand.Business.Checkout.Commands.Handlers.Orders;

public class CheckOrderStatusCommandHandler
{
    private readonly IOrderService _orderService;

    public void Handle()
    {
        _orderService.UpdateOrder();
    }
}
`

func TestFileScopeReadsNamespaceAndUsings(t *testing.T) {
	tree := parse(t, fileScoped)
	got := FileScope(tree.RootNode(), []byte(fileScoped))
	if got.Namespace != "Grand.Business.Checkout.Commands.Handlers.Orders" {
		t.Errorf("Namespace = %q", got.Namespace)
	}
	// An alias and a `using static` keep their mark; the global using counts
	// for its own file.
	want := []extract.Using{
		{Target: "Grand.Business.Core.Interfaces.Checkout.Orders"}, {Target: "Grand.Domain.Orders"},
		{Target: "System.Math", Static: true}, {Target: "System.Text.Json", Alias: "Json"},
		{Target: "Grand.Mediator"},
	}
	if !reflect.DeepEqual(got.Usings, want) {
		t.Errorf("Usings = %v, want %v", got.Usings, want)
	}
}

// A using inside a block namespace still names a namespace the file imports.
func TestFileScopeReadsUsingsInsideBlockNamespace(t *testing.T) {
	src := `namespace Bit.Api
{
    using Bit.Core.Services;
    public class A {}
}`
	got := FileScope(parse(t, src).RootNode(), []byte(src))
	if got.Namespace != "" || !reflect.DeepEqual(got.Usings, []extract.Using{{Target: "Bit.Core.Services"}}) {
		t.Errorf("got %+v", got)
	}
	if empty := FileScope(nil, nil); empty.Namespace != "" || empty.Usings != nil {
		t.Errorf("nil root: %+v", empty)
	}
}

// The wrapped emitter puts a file-scoped namespace in front of every symbol and
// edge source, as nesting does for a block namespace, and hands every edge the
// file's usings. Targets stay as written: binding them is the resolver's job.
func TestScopedEmitterQualifiesAndCarriesUsings(t *testing.T) {
	tree := parse(t, fileScoped)
	scope := FileScope(tree.RootNode(), []byte(fileScoped))
	em := &rec{}
	if err := (Extractor{}).Extract(tree, []byte(fileScoped), "f.cs", scope.Emitter(em)); err != nil {
		t.Fatal(err)
	}
	const ns = "Grand.Business.Checkout.Commands.Handlers.Orders"
	e := em.edge(t, model.EdgeCalls, ns+".CheckOrderStatusCommandHandler.Handle", "IOrderService.UpdateOrder")
	if !reflect.DeepEqual(e.Usings, scope.Usings) {
		t.Errorf("edge Usings = %v, want %v", e.Usings, scope.Usings)
	}
	em.edge(t, model.EdgeComposes, ns+".CheckOrderStatusCommandHandler", "IOrderService")

	sym := &rec{}
	wrapped := scope.Emitter(sym)
	_ = wrapped.Symbol(extract.EmittedSymbol{Qualified: "Handler", Kind: model.KindClass})
	_ = wrapped.Symbol(extract.EmittedSymbol{Qualified: "Handler.Handle", ParentQualified: "Handler", Kind: model.KindMethod})
	if sym.symbols[0].Qualified != ns+".Handler" || sym.symbols[0].ParentQualified != "" {
		t.Errorf("top-level type: %+v", sym.symbols[0])
	}
	if sym.symbols[1].Qualified != ns+".Handler.Handle" || sym.symbols[1].ParentQualified != ns+".Handler" {
		t.Errorf("member: %+v", sym.symbols[1])
	}
	// A file-level using edge has no source; it keeps none.
	_ = wrapped.Edge(extract.EmittedEdge{TargetQualified: "System", Kind: model.EdgeImports})
	if got := sym.edges[0].SourceQualified; got != "" {
		t.Errorf("imports source = %q", got)
	}
}

// With no file-scoped namespace, names pass through untouched.
func TestScopedEmitterWithoutNamespaceKeepsNames(t *testing.T) {
	sym := &rec{}
	wrapped := Scope{}.Emitter(sym)
	_ = wrapped.Symbol(extract.EmittedSymbol{Qualified: "Api.Handler", ParentQualified: "Api"})
	if sym.symbols[0].Qualified != "Api.Handler" || sym.symbols[0].ParentQualified != "Api" {
		t.Errorf("got %+v", sym.symbols[0])
	}
}

// streams records the two optional name streams the generic pass type-asserts.
type streams struct {
	rec
	mentions, annotated []string
}

func (s *streams) MentionName(n string) error { s.mentions = append(s.mentions, n); return nil }
func (s *streams) LangspecAnnotatedName(n string) error {
	s.annotated = append(s.annotated, n)
	return nil
}

// The wrapper must not swallow the optional streams: the dead-code voice reads
// annotated names, and both carry bare names, so they pass through unprefixed.
func TestScopedEmitterForwardsOptionalStreams(t *testing.T) {
	s := &streams{}
	wrapped := Scope{Namespace: "Ns"}.Emitter(s)
	if err := wrapped.(extract.MentionEmitter).MentionName("Run"); err != nil {
		t.Fatal(err)
	}
	if err := wrapped.(extract.LangspecHarvestEmitter).LangspecAnnotatedName("Get"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.mentions, []string{"Run"}) || !reflect.DeepEqual(s.annotated, []string{"Get"}) {
		t.Errorf("mentions %v annotated %v", s.mentions, s.annotated)
	}
	// An emitter without the streams makes them a no-op, as before.
	plain := Scope{Namespace: "Ns"}.Emitter(&rec{})
	if plain.(extract.MentionEmitter).MentionName("x") != nil || plain.(extract.LangspecHarvestEmitter).LangspecAnnotatedName("x") != nil {
		t.Error("no-op stream returned an error")
	}
}

type failing struct{}

func (failing) Symbol(extract.EmittedSymbol) error { return errors.New("boom") }
func (failing) Edge(extract.EmittedEdge) error     { return errors.New("boom") }

func TestScopedEmitterPassesErrorsThrough(t *testing.T) {
	wrapped := Scope{Namespace: "Ns"}.Emitter(failing{})
	if wrapped.Symbol(extract.EmittedSymbol{}) == nil || wrapped.Edge(extract.EmittedEdge{}) == nil {
		t.Error("error swallowed")
	}
}
