package langspec

import (
	"errors"
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// The registered Kotlin extractor runs both passes: the generic table for
// symbols, inheritance and imports, and the walker for the holder edge and
// the typed receiver.
func TestKotlinRegisteredExtractorRunsBothPasses(t *testing.T) {
	src := `import shop.pay.PaymentGateway

class OrderService(private val payments: PaymentGateway) : BaseService() {
    fun place() {
        payments.charge()
    }
}`
	em := &edgeEmitter{}
	runReal(t, "kotlin", ".kt", src, em)

	var names []string
	for _, s := range em.symbols {
		names = append(names, s.Qualified)
	}
	for _, want := range []string{"OrderService", "OrderService.place"} {
		if !contains(names, want) {
			t.Errorf("generic pass lost symbol %q, got %v", want, names)
		}
	}
	for _, w := range []extract.EmittedEdge{
		{SourceQualified: "OrderService", TargetQualified: "BaseService", Kind: model.EdgeInherits},
		{SourceQualified: "OrderService", TargetQualified: "PaymentGateway", Kind: model.EdgeComposes},
		{SourceQualified: "OrderService.place", TargetQualified: "PaymentGateway.charge", Kind: model.EdgeCalls},
		{SourceQualified: "", TargetQualified: "shop.pay.PaymentGateway", Kind: model.EdgeImports},
	} {
		if !hasEdge(em.edges, w) {
			t.Errorf("missing %s edge %q -> %q in %v", w.Kind, w.SourceQualified, w.TargetQualified, em.edges)
		}
	}
	for _, e := range em.edges {
		if e.Kind == model.EdgeCalls && e.TargetQualified == "payments.charge" {
			t.Errorf("a call has two owners: the generic pass still emits %v", e)
		}
	}
}

// The registered extractor reports Kotlin's identity, not the wrapper's own.
func TestKotlinRegisteredExtractorIdentity(t *testing.T) {
	ex := extract.ForExtension(".kt")
	if ex.Language() != "kotlin" {
		t.Errorf("Language = %q", ex.Language())
	}
	if got := ex.Extensions(); len(got) != 2 || got[0] != ".kt" || got[1] != ".kts" {
		t.Errorf("Extensions = %v", got)
	}
	if ex.Tier() != extract.TierStandard {
		t.Errorf("Tier = %q", ex.Tier())
	}
	if ex.Grammar() == nil {
		t.Error("Grammar returned nil")
	}
	if err := ex.Extract(nil, nil, "f.kt", &edgeEmitter{}); err != nil {
		t.Errorf("nil tree: %v", err)
	}
}

// A failure in the generic pass aborts before the walker runs.
func TestKotlinGenericPassErrorStopsTheWalker(t *testing.T) {
	src := `class C(val foo: Foo)`
	ex := extract.ForExtension(".kt")
	tree := parse(t, ex.Grammar(), src)
	em := &symbolErrEmitter{}
	if err := ex.Extract(tree, []byte(src), "f.kt", em); !errors.Is(err, errSymbol) {
		t.Fatalf("Extract err = %v, want errSymbol", err)
	}
	if len(em.edges) != 0 {
		t.Errorf("walker ran after the generic pass failed: %v", em.edges)
	}
}

// The scan reaches HarvestsMentions through a type assertion, so the wrapper
// must answer for the walker, which harvests Kotlin's mentions; the generic
// pass harvests none (its definition skip reads a name field this grammar
// lacks), so a Kotlin symbol is never proven against two harvests.
func TestKotlinHarvestsMentionsThroughTheWalker(t *testing.T) {
	mh, ok := extract.ForExtension(".kt").(extract.MentionHarvester)
	if !ok || !mh.HarvestsMentions() {
		t.Fatal("the registered Kotlin extractor does not report its harvest")
	}
	em := &harvestEmitter{}
	runReal(t, "kotlin", ".kt", "class A {\n    fun used() {}\n    fun caller() { used() }\n}\n", em)
	if !contains(em.mentions, "used") || contains(em.mentions, "caller") {
		t.Errorf("mentions = %v, want used and not the declared-only caller", em.mentions)
	}
}

// An extension function is a method of the type it extends, and an object's
// or companion's members are the type's: each is the qualified name a typed
// or PascalCase call binds to.
func TestKotlinExtensionsAndObjectsQualifyUnderTheirType(t *testing.T) {
	src := `class OrderService(val repo: Repo) {
    companion object {
        fun make(): OrderService = TODO()
    }

    fun go(o: Order) {
        o.total()
        Registry.get()
        OrderService.make()
    }
}

object Registry {
    fun get() {}
}

fun Order.total(): Money = Money(1)

fun String.slug() = this
`
	em := &edgeEmitter{}
	runReal(t, "kotlin", ".kt", src, em)

	want := map[string]extract.EmittedSymbol{
		"Order.total":       {Kind: model.KindMethod, ParentQualified: "Order"},
		"Registry.get":      {Kind: model.KindMethod, ParentQualified: "Registry"},
		"OrderService.make": {Kind: model.KindMethod, ParentQualified: "OrderService"},
		"slug":              {Kind: model.KindFunction},
	}
	got := map[string]extract.EmittedSymbol{}
	for _, s := range em.symbols {
		got[s.Qualified] = s
	}
	for q, w := range want {
		s, ok := got[q]
		if !ok || s.Kind != w.Kind || s.ParentQualified != w.ParentQualified {
			t.Errorf("symbol %q = %+v (found %v), want kind %s parent %q", q, s, ok, w.Kind, w.ParentQualified)
		}
	}
	for _, target := range []string{"Order.total", "Registry.get", "OrderService.make"} {
		if !hasEdge(em.edges, extract.EmittedEdge{SourceQualified: "OrderService.go", TargetQualified: target, Kind: model.EdgeCalls}) {
			t.Errorf("missing call OrderService.go -> %s in %v", target, em.edges)
		}
	}
	if !hasEdge(em.edges, extract.EmittedEdge{SourceQualified: "Order.total", TargetQualified: "Money", Kind: model.EdgeCalls}) {
		t.Errorf("the extension's calls do not come from Order.total: %v", em.edges)
	}
}

// The package qualifies what both passes emit, and every edge carries the
// file's imports, so two classes of one name in two packages stay apart.
func TestKotlinRegisteredExtractorQualifiesWithThePackage(t *testing.T) {
	src := `package shop.orders

import shop.pay.PaymentGateway

class OrderService(private val payments: PaymentGateway) {
    fun place() {
        payments.charge()
    }
}

fun Order.total() = 1
`
	em := &edgeEmitter{}
	runReal(t, "kotlin", ".kt", src, em)

	var names []string
	for _, s := range em.symbols {
		names = append(names, s.Qualified)
	}
	for _, want := range []string{"shop.orders.OrderService", "shop.orders.OrderService.place", "shop.orders.Order.total"} {
		if !contains(names, want) {
			t.Errorf("missing symbol %q, got %v", want, names)
		}
	}
	for _, w := range []extract.EmittedEdge{
		{SourceQualified: "shop.orders.OrderService", TargetQualified: "PaymentGateway", Kind: model.EdgeComposes},
		{SourceQualified: "shop.orders.OrderService.place", TargetQualified: "PaymentGateway.charge", Kind: model.EdgeCalls},
	} {
		if !hasEdge(em.edges, w) {
			t.Errorf("missing %s edge %q -> %q in %v", w.Kind, w.SourceQualified, w.TargetQualified, em.edges)
		}
	}
	for _, e := range em.edges {
		if len(e.Usings) != 2 || e.Usings[0].Target != "shop.pay.PaymentGateway" || e.Usings[1].Target != "shop.orders" {
			t.Errorf("edge %v does not carry the file's imports and own package", e)
		}
	}
}

// A Kotlin interface shares class_declaration with a class in this grammar;
// it is indexed as an interface, which is what lets blast follow a call on
// the interface to the class that implements it.
func TestKotlinInterfaceIsIndexedAsInterface(t *testing.T) {
	src := `interface PaymentGateway {
    fun charge()
}

fun interface Handler {
    fun handle()
}

class StripeGateway : PaymentGateway {
    override fun charge() {}
}

enum class Color { RED }
`
	em := &edgeEmitter{}
	runReal(t, "kotlin", ".kt", src, em)
	want := map[string]model.SymbolKind{
		"PaymentGateway": model.KindInterface,
		"Handler":        model.KindInterface,
		"StripeGateway":  model.KindClass,
		"Color":          model.KindClass,
	}
	for _, s := range em.symbols {
		if k, ok := want[s.Qualified]; ok && s.Kind != k {
			t.Errorf("%s kind = %s, want %s", s.Qualified, s.Kind, k)
		}
	}
}
