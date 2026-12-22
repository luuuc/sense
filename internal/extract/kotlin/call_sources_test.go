package kotlin

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// Code a class runs outside any function is the class's: a constructor
// default, a property initializer, a delegate, a getter and a setter, an init
// block and a secondary constructor all call from the class, with the
// class's properties typing their receivers and a secondary constructor's
// parameters typing its own body.
func TestClassBodyCodeCallsFromTheClass(t *testing.T) {
	em := mustRun(t, `
class Cart(private val repo: CartRepository, private val size: Int = defaultSize()) {
    private val label = makeLabel()
    private val lz by lazy { compute() }
    private val count: Int
        get() = countIt()
    var name: String = ""
        set(v) { rename(v) }
    init {
        repo.load()
    }
    constructor(gw: Gateway) : this(gw.repo()) {
        gw.open()
    }
}
`)
	for _, target := range []string{"defaultSize", "makeLabel", "lazy", "compute", "countIt", "rename", "CartRepository.load", "Gateway.open"} {
		if e := em.edge(t, model.EdgeCalls, "Cart", target); e.Confidence != extract.ConfidenceStatic {
			t.Errorf("Cart -> %s confidence = %v", target, e.Confidence)
		}
	}
}

// A top-level property has no class to own its calls, and a property inside
// a function is a local the function already walks: neither calls from a
// class.
func TestPropertiesOutsideAClassStayWithTheirOwner(t *testing.T) {
	em := mustRun(t, `
val banner = render()

class Page {
    fun show() {
        val title = render()
    }
}
`)
	if em.hasEdgeTarget("render") && len(em.edges) != 1 {
		t.Fatalf("edges = %v, want only Page.show -> render", em.edges)
	}
	em.edge(t, model.EdgeCalls, "Page.show", "render")
}

// An infix call names its function between its operands: through a typed
// left operand it is that type's member, through an untyped one decision
// 0003 applies, and the standard library's infix functions (`to`, `until`)
// are common names that bind nothing.
func TestInfixCallsAreCalls(t *testing.T) {
	em := mustRun(t, `
class Money(private val rates: Rates) {
    fun use(other: Money, x: Money) {
        val a = rates over other
        val b = x over other
        val c = load() over other
        val d = 1 to 2
        for (i in 0 until 3) {}
    }
}
`)
	if e := em.edge(t, model.EdgeCalls, "Money.use", "Rates.over"); e.Confidence != extract.ConfidenceStatic {
		t.Errorf("typed infix confidence = %v", e.Confidence)
	}
	em.edge(t, model.EdgeCalls, "Money.use", "Money.over")
	if e := em.edge(t, model.EdgeCalls, "Money.use", "load().over"); e.Confidence != extract.ConfidenceNameCollision {
		t.Errorf("untyped infix confidence = %v", e.Confidence)
	}
	for _, common := range []string{"1.to", "0.until"} {
		if em.hasEdgeTarget(common) {
			t.Errorf("standard-library infix %s was emitted", common)
		}
	}
}

// A comment is a named child too: one between the operands must not hide
// the call.
func TestInfixCallsSeePastComments(t *testing.T) {
	em := mustRun(t, `
class Money(private val rates: Rates) {
    fun use(other: Money) {
        rates /* fx */ over other
        rates over // fx
            other
    }
}
`)
	n := 0
	for _, e := range em.edges {
		if e.Kind == model.EdgeCalls && e.SourceQualified == "Money.use" && e.TargetQualified == "Rates.over" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("Rates.over edges = %d, want 2, in %v", n, em.edges)
	}
}

// Broken code parses an infix call around an ERROR part: it names nothing.
func TestBrokenInfixCallsNameNothing(t *testing.T) {
	em := mustRun(t, `
class Money(private val rates: Rates) {
    fun use(other: Money) {
        rates over ) other
    }
}
`)
	em.noEdge(t, model.EdgeCalls, "Money.use", "Rates.over")
}

// A callable reference hands its function to something that calls it:
// `::f` is f, `Type::m` is Type.m, `x::m` is m on x's type, and an untyped
// value's reference follows decision 0003. `::class` names no function.
func TestCallableReferencesAreCalls(t *testing.T) {
	em := mustRun(t, `
class Prices(private val tax: TaxTable) {
    fun all(xs: List<Int>, other: Rates) {
        xs.map(::double)
        xs.map(Money::of)
        xs.map(tax::apply)
        xs.map(other::convert)
        xs.map(helper::adjust)
        xs.map(helper::map)
        val k = Prices::class
    }
}
`)
	for _, target := range []string{"double", "Money.of", "TaxTable.apply", "Rates.convert"} {
		if e := em.edge(t, model.EdgeCalls, "Prices.all", target); e.Confidence != extract.ConfidenceStatic {
			t.Errorf("%s confidence = %v", target, e.Confidence)
		}
	}
	if e := em.edge(t, model.EdgeCalls, "Prices.all", "helper.adjust"); e.Confidence != extract.ConfidenceNameCollision {
		t.Errorf("untyped reference confidence = %v", e.Confidence)
	}
	if em.hasEdgeTarget("helper.map") {
		t.Error("common name through an untyped reference was emitted")
	}
	for _, e := range em.edges {
		if e.TargetQualified == "Prices.class" || e.TargetQualified == "class" {
			t.Errorf("::class emitted %v", e)
		}
	}
}

// `this::m` is the class's own method, as `this.m()` is, and a chained
// receiver (`a.b::m`) follows decision 0003 like a chained call. The grammar
// parses both as a navigation, which as a plain property read names nothing.
func TestNavigationReferencesAreCalls(t *testing.T) {
	em := mustRun(t, `
class Job(private val cfg: Config) {
    fun run(xs: List<Int>) {
        xs.forEach(this::step)
        xs.forEach(cfg.rules::check)
        val n = cfg.limit
    }
    fun step(x: Int) {}
}
`)
	em.edge(t, model.EdgeCalls, "Job.run", "step")
	if e := em.edge(t, model.EdgeCalls, "Job.run", "cfg.rules.check"); e.Confidence != extract.ConfidenceNameCollision {
		t.Errorf("chained reference confidence = %v", e.Confidence)
	}
	if em.hasEdgeTarget("cfg.limit") || em.hasEdgeTarget("Config.limit") {
		t.Error("a property read was emitted as a call")
	}
}
