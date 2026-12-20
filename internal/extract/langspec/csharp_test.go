package langspec

import (
	"errors"
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/grammars"
	"github.com/luuuc/sense/internal/model"
)

// edgeEmitter records edges alongside the harvest streams harvestEmitter
// already captures, so a test can assert what the registered extractor emits.
type edgeEmitter struct {
	harvestEmitter
	edges []extract.EmittedEdge
}

func (e *edgeEmitter) Edge(ed extract.EmittedEdge) error {
	e.edges = append(e.edges, ed)
	return nil
}

// The registered C# extractor runs both passes: the generic table for symbols,
// inheritance and usings, and the dedicated walker for the holder edge and the
// typed receiver. Neither half is reachable through the registry alone, so the
// composition is what this asserts.
func TestCSharpRegisteredExtractorRunsBothPasses(t *testing.T) {
	src := `using System;

namespace Api
{
    public class PoliciesController : Controller
    {
        private readonly IPolicyQuery _policyQuery;

        public void Get()
        {
            _policyQuery.RunAsync();
        }
    }
}`
	em := &edgeEmitter{}
	runReal(t, "csharp", ".cs", src, em)

	var names []string
	for _, s := range em.symbols {
		names = append(names, s.Qualified)
	}
	for _, want := range []string{"Api", "Api.PoliciesController", "Api.PoliciesController.Get"} {
		if !contains(names, want) {
			t.Errorf("generic pass lost symbol %q, got %v", want, names)
		}
	}

	want := []extract.EmittedEdge{
		{SourceQualified: "Api.PoliciesController", TargetQualified: "Controller", Kind: model.EdgeInherits},
		{SourceQualified: "Api.PoliciesController", TargetQualified: "IPolicyQuery", Kind: model.EdgeComposes},
		{SourceQualified: "Api.PoliciesController.Get", TargetQualified: "IPolicyQuery.RunAsync", Kind: model.EdgeCalls},
		{SourceQualified: "", TargetQualified: "System", Kind: model.EdgeImports},
	}
	for _, w := range want {
		if !hasEdge(em.edges, w) {
			t.Errorf("missing %s edge %q -> %q in %v", w.Kind, w.SourceQualified, w.TargetQualified, em.edges)
		}
	}
}

// The registered extractor reports C#'s identity, not the wrapper's own.
func TestCSharpRegisteredExtractorIdentity(t *testing.T) {
	ex := extract.ForExtension(".cs")
	if ex.Language() != "csharp" {
		t.Errorf("Language = %q", ex.Language())
	}
	if got := ex.Extensions(); len(got) != 1 || got[0] != ".cs" {
		t.Errorf("Extensions = %v", got)
	}
	if ex.Tier() != extract.TierStandard {
		t.Errorf("Tier = %q", ex.Tier())
	}
	if ex.Grammar() == nil {
		t.Error("Grammar returned nil")
	}
	if err := ex.Extract(nil, nil, "f.cs", &edgeEmitter{}); err != nil {
		t.Errorf("nil tree: %v", err)
	}
}

// symbolErrEmitter fails on the first symbol, which only the generic pass
// emits — the walker that follows never runs.
type symbolErrEmitter struct{ edgeEmitter }

var errSymbol = errors.New("symbol write failed")

func (symbolErrEmitter) Symbol(extract.EmittedSymbol) error { return errSymbol }

// A failure in the generic pass aborts before the C# walker runs, so the scan
// harness sees the first error rather than a file half-written by two passes.
func TestCSharpGenericPassErrorStopsTheWalker(t *testing.T) {
	src := `class C { private IFoo _foo; }`
	ex := extract.ForExtension(".cs")
	tree := parse(t, ex.Grammar(), src)
	em := &symbolErrEmitter{}
	if err := ex.Extract(tree, []byte(src), "f.cs", em); !errors.Is(err, errSymbol) {
		t.Fatalf("Extract err = %v, want errSymbol", err)
	}
	if len(em.edges) != 0 {
		t.Errorf("walker ran after the generic pass failed: %v", em.edges)
	}
}

func contains(haystack []string, needle string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}

func hasEdge(edges []extract.EmittedEdge, want extract.EmittedEdge) bool {
	for _, e := range edges {
		if e.Kind == want.Kind && e.SourceQualified == want.SourceQualified &&
			e.TargetQualified == want.TargetQualified {
			return true
		}
	}
	return false
}

// The scan reaches HarvestsMentions through a type assertion, so the composed C# extractor
// has to satisfy MentionHarvester itself: a wrapper that merely embeds a generic pass that
// implements it does not, and the language silently stops being harvestable.
func TestCSharpExtractorSatisfiesMentionHarvester(t *testing.T) {
	ex := extract.ForExtension(".cs")
	if ex == nil {
		t.Fatal("no extractor registered for .cs")
	}
	if _, ok := ex.(extract.MentionHarvester); !ok {
		t.Fatal("the registered C# extractor is not a MentionHarvester, so scan can never mark it harvested")
	}
}

// Forwarding is the point, not the constant: today C# declares no MentionKinds and the
// honest answer is false, and the moment a spec declares them the wrapper must say true.
func TestCSharpHarvestsMentionsForwardsTheSpec(t *testing.T) {
	quiet := csharpExtractor{generic: New(langSpec{
		Name: "csharp-quiet", Exts: []string{".csq"}, Grammar: grammars.CSharp(),
	})}
	if quiet.HarvestsMentions() {
		t.Error("a spec with no MentionKinds must not report itself as harvesting")
	}

	loud := csharpExtractor{generic: New(langSpec{
		Name: "csharp-loud", Exts: []string{".csl"}, Grammar: grammars.CSharp(),
		MentionKinds: []string{"identifier"},
	})}
	if !loud.HarvestsMentions() {
		t.Error("a spec declaring MentionKinds must report itself as harvesting")
	}
}

// A file-scoped namespace qualifies what BOTH passes emit, as nesting does for
// a block namespace, and every edge carries the file's usings.
func TestCSharpRegisteredExtractorQualifiesFileScopedNamespace(t *testing.T) {
	src := `using Shop.Services;

namespace Shop.Api;

public class OrdersController : Controller
{
    private readonly IOrderService _orders;

    public void Get()
    {
        _orders.Find();
    }
}`
	em := &edgeEmitter{}
	runReal(t, "csharp", ".cs", src, em)

	var names []string
	for _, s := range em.symbols {
		names = append(names, s.Qualified)
	}
	for _, want := range []string{"Shop.Api.OrdersController", "Shop.Api.OrdersController.Get"} {
		if !contains(names, want) {
			t.Errorf("missing symbol %q, got %v", want, names)
		}
	}
	for _, w := range []extract.EmittedEdge{
		{SourceQualified: "Shop.Api.OrdersController", TargetQualified: "Controller", Kind: model.EdgeInherits},
		{SourceQualified: "Shop.Api.OrdersController", TargetQualified: "IOrderService", Kind: model.EdgeComposes},
		{SourceQualified: "Shop.Api.OrdersController.Get", TargetQualified: "IOrderService.Find", Kind: model.EdgeCalls},
	} {
		if !hasEdge(em.edges, w) {
			t.Errorf("missing %s edge %q -> %q in %v", w.Kind, w.SourceQualified, w.TargetQualified, em.edges)
		}
	}
	for _, e := range em.edges {
		if len(e.Usings) != 1 || e.Usings[0] != (extract.Using{Target: "Shop.Services"}) {
			t.Errorf("edge %q -> %q Usings = %v", e.SourceQualified, e.TargetQualified, e.Usings)
		}
	}
}

// A qualified or generic base is one base, written as the resolver needs it:
// the qualifier kept for the namespace lane, the type arguments dropped.
// Split, `Tokens.ExpiringTokenable` named two bases, and `IScene<Request,
// Result>` made its type arguments bases of the class.
func TestCSharpQualifiedAndGenericBaseIsOneBase(t *testing.T) {
	src := `namespace Bit.Core.Auth;

public class OrgDeleteTokenable : Tokens.ExpiringTokenable, IScene<Request, Result>
{
}`
	em := &edgeEmitter{}
	runReal(t, "csharp", ".cs", src, em)
	var bases []string
	for _, e := range em.edges {
		if e.Kind == model.EdgeInherits {
			bases = append(bases, e.TargetQualified)
		}
	}
	if len(bases) != 2 || bases[0] != "Tokens.ExpiringTokenable" || bases[1] != "IScene" {
		t.Errorf("bases = %v, want [Tokens.ExpiringTokenable IScene]", bases)
	}
}
