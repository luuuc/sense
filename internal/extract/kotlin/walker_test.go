package kotlin

import (
	"errors"
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// The pitch's example: a Spring service is constructor injection all the
// way down. Each `val` constructor parameter is something the class holds,
// and a call through it names the parameter's declared type, not a bare verb.
const orderService = `
package shop.orders

@Service
class OrderService(private val repo: OrderRepository, private val payments: PaymentGateway) {
    fun place(o: Order) = payments.charge(o.total).also { repo.save(o) }
}
`

func TestConstructorPropertiesAreHeldAndTypeTheirReceivers(t *testing.T) {
	em := mustRun(t, orderService)
	em.edge(t, model.EdgeComposes, "OrderService", "OrderRepository")
	em.edge(t, model.EdgeComposes, "OrderService", "PaymentGateway")
	charge := em.edge(t, model.EdgeCalls, "OrderService.place", "PaymentGateway.charge")
	if charge.Confidence != extract.ConfidenceStatic || charge.Line == nil || *charge.Line != 6 {
		t.Errorf("charge edge = %+v, want static confidence on line 6", charge)
	}
	em.edge(t, model.EdgeCalls, "OrderService.place", "OrderRepository.save")
}

// A plain constructor parameter (no val/var) is not a property: the class
// does not hold it, and a method cannot call through it.
func TestPlainConstructorParameterIsNotHeld(t *testing.T) {
	em := mustRun(t, `
class Svc(clock: Clock, val log: Logger) {
    fun run() { log.info("x") }
}
`)
	em.noEdge(t, model.EdgeComposes, "Svc", "Clock")
	em.edge(t, model.EdgeComposes, "Svc", "Logger")
	em.edge(t, model.EdgeCalls, "Svc.run", "Logger.info")
}

// A body property is held too: its type is the written annotation, or the
// class it is constructed from. `this.x` is the same receiver as `x`.
func TestBodyPropertiesAreHeldAndTypeTheirReceivers(t *testing.T) {
	em := mustRun(t, `
class Svc {
    private val clock: Clock = SystemClock()
    var cache = Cache()
    lateinit var log: Logger?
    private val names: List<Name> = listOf()
    val ids = listOf(1)

    fun run() {
        clock.now()
        this.cache.evict()
        log.warn()
    }
}
`)
	for _, typ := range []string{"Clock", "Cache", "Logger", "Name"} {
		em.edge(t, model.EdgeComposes, "Svc", typ)
	}
	em.noEdge(t, model.EdgeComposes, "Svc", "SystemClock")
	em.edge(t, model.EdgeCalls, "Svc.run", "Clock.now")
	em.edge(t, model.EdgeCalls, "Svc.run", "Cache.evict")
	em.edge(t, model.EdgeCalls, "Svc.run", "Logger.warn")
}

// A builtin type is not a relationship, and neither is a class holding its
// own type. A qualified type keeps its qualifier for the resolver.
func TestDeclaredTypesReduceToTheIndexedName(t *testing.T) {
	em := mustRun(t, `
class Node(val name: String, val count: Int, val next: Node?, val clock: java.time.Clock, val f: (Int) -> Unit)
`)
	for _, typ := range []string{"String", "Int", "Node"} {
		em.noEdge(t, model.EdgeComposes, "Node", typ)
	}
	em.edge(t, model.EdgeComposes, "Node", "java.time.Clock")
	if len(em.edges) != 1 {
		t.Errorf("edges = %v, want only the java.time.Clock holder", em.edges)
	}
}

// A function parameter and a local types its receiver like a property does,
// from its annotation or its constructor call; a local with no witness hides
// a property of the same name, and `this.x` still reaches the property.
func TestParametersAndLocalsTypeTheirReceivers(t *testing.T) {
	em := mustRun(t, `
class Svc(private val repo: OrderRepository) {
    fun run(gateway: PaymentGateway) {
        gateway.charge()
        val builder = OrderBuilder()
        builder.build()
        val audit: AuditLog = load()
        audit.write()
        val repo = other()
        repo.lookup()
        this.repo.save()
    }
}
`)
	em.edge(t, model.EdgeCalls, "Svc.run", "PaymentGateway.charge")
	em.edge(t, model.EdgeCalls, "Svc.run", "OrderBuilder")
	em.edge(t, model.EdgeCalls, "Svc.run", "OrderBuilder.build")
	em.edge(t, model.EdgeCalls, "Svc.run", "AuditLog.write")
	em.edge(t, model.EdgeCalls, "Svc.run", "repo.lookup")
	em.edge(t, model.EdgeCalls, "Svc.run", "OrderRepository.save")
	em.noEdge(t, model.EdgeCalls, "Svc.run", "OrderRepository.lookup")
}

// A top-level function has no class: it is its own scope, and a nested
// class opens a fresh member table under its outer class's name.
func TestScopesMatchTheGenericPass(t *testing.T) {
	em := mustRun(t, `
fun main(args: Array<String>) {
    val d = Dog()
    d.speak()
}

class Outer(val a: Alpha) {
    class Inner(val b: Beta) {
        fun go() { b.run() }
    }
}
`)
	em.edge(t, model.EdgeCalls, "main", "Dog.speak")
	em.edge(t, model.EdgeComposes, "Outer", "Alpha")
	em.edge(t, model.EdgeComposes, "Outer.Inner", "Beta")
	em.edge(t, model.EdgeCalls, "Outer.Inner.go", "Beta.run")
}

type failing struct{ rec }

func (failing) Edge(extract.EmittedEdge) error { return errors.New("boom") }

// An emitter error stops the walk and comes back to the caller.
func TestEmitterErrorPropagates(t *testing.T) {
	for _, src := range []string{
		"class A(val b: B)",
		"class A { val b: B = B() }",
		"fun f() { g() }",
		"class A { fun f() { g() } }",
		"class A { class C { fun f() { g() } } }",
		"interface R : Repo<Order>",
	} {
		err := (Extractor{}).Extract(parse(t, src), []byte(src), "f.kt", &failing{})
		if err == nil {
			t.Errorf("%q: emitter error was swallowed", src)
		}
	}
}

// Shapes that name no single property or callee emit nothing for it, and
// do not stop the walk: a destructuring declaration, a call on a call
// result or a parenthesized expression, a generic or qualified constructor.
func TestUnnamedShapesAreSkipped(t *testing.T) {
	em := mustRun(t, `
class Svc {
    val (a, b) = pair()
    val made = shop.Cache()
    fun run() {
        val (c, d) = pair()
        factory()()
        (handler)()
        val e = mutableListOf<Item>()
        e.size
        val g = Gauge()
        g.tick()
    }
}
`)
	if len(em.edges) == 0 {
		t.Fatal("walk stopped early")
	}
	for _, e := range em.edges {
		if e.Kind == model.EdgeComposes {
			t.Errorf("unexpected holder edge %v", e)
		}
	}
	em.edge(t, model.EdgeCalls, "Svc.run", "factory")
	em.edge(t, model.EdgeCalls, "Svc.run", "Gauge.tick")
}

// A vararg or annotated parameter still types its receiver, a local class
// is not walked as part of the function (langspec indexes none), and a
// call through a parenthesized member names nothing.
func TestFunctionBodyShapes(t *testing.T) {
	em := mustRun(t, `
fun f(vararg xs: Item, @Ann y: Yard) {
    y.mow()
    class Local { fun g() { h() } }
    x.(handler)()
}
`)
	em.edge(t, model.EdgeCalls, "f", "Yard.mow")
	if em.hasEdgeTarget("h") {
		t.Error("a local class's call was attributed to its function")
	}
	if len(em.edges) != 1 {
		t.Errorf("edges = %v, want only Yard.mow", em.edges)
	}
}

// Error recovery can hand the walker a declaration with no name, a call with
// no callee or a navigation with no suffix. Each names nothing and does not
// panic; the shapes are read off nodes that lack the expected child.
func TestMalformedNodesNameNothing(t *testing.T) {
	src := "val x = 1"
	root := parse(t, src).RootNode()
	w := &walker{source: []byte(src), emit: &rec{}}
	if got := declName(root, w.source); got != "" {
		t.Errorf("declName = %q", got)
	}
	if err := w.walkClass(root, nil); err != nil {
		t.Errorf("walkClass on a nameless node: %v", err)
	}
	if got := w.scoped(root, nil); len(got) != 0 {
		t.Errorf("scoped = %v", got)
	}
	if got, _ := w.callTarget(nil, &funcScope{}); got != "" {
		t.Errorf("callTarget(nil) = %q", got)
	}
	if got := suffixName(root, w.source); got != "" {
		t.Errorf("suffixName = %q", got)
	}
}

// A lambda or local function opens its own scope: its parameters hide a
// property of the same name (typed ones are witnesses), and a local declared
// inside it is gone after it. Otherwise a shadowing name binds a wrong edge
// at full confidence.
func TestNestedScopesShadowAndDoNotLeak(t *testing.T) {
	em := mustRun(t, `
class S(val repo: OrderRepository) {
    fun f() {
        items.forEach { repo -> repo.lookup() }
        items.map { r: Other -> r.go() }
        fun g(repo: Other) { repo.check() }
        run { val tmp = Tmp() }
        tmp.go()
        repo.save()
    }
}
`)
	em.noEdge(t, model.EdgeCalls, "S.f", "OrderRepository.lookup")
	em.edge(t, model.EdgeCalls, "S.f", "repo.lookup")
	em.edge(t, model.EdgeCalls, "S.f", "Other.go")
	em.edge(t, model.EdgeCalls, "S.f", "Other.check")
	em.noEdge(t, model.EdgeCalls, "S.f", "Tmp.go")
	em.edge(t, model.EdgeCalls, "S.f", "OrderRepository.save")
}

// A JPA @OneToMany holds a collection of its entity: the class composes the
// element type. A call through the property is still a call on the
// collection, so the receiver stays the collection type.
func TestCollectionPropertyComposesItsElementType(t *testing.T) {
	em := mustRun(t, `
class Order(
    @OneToMany(mappedBy = "order") val lines: MutableList<OrderLine> = mutableListOf(),
    val tags: Set<Tag>,
    val byId: Map<Long, Customer>,
    val names: List<String>,
    val maybe: List<Item>?,
    val raw: List,
) {
    fun count() { lines.size() }
}
`)
	em.edge(t, model.EdgeComposes, "Order", "OrderLine")
	em.edge(t, model.EdgeComposes, "Order", "Tag")
	em.edge(t, model.EdgeComposes, "Order", "Customer")
	em.edge(t, model.EdgeComposes, "Order", "Item")
	em.edge(t, model.EdgeCalls, "Order.count", "MutableList.size")
	for _, typ := range []string{"MutableList", "Set", "Map", "List", "String", "Long"} {
		em.noEdge(t, model.EdgeComposes, "Order", typ)
	}
}

// A supertype's type arguments are types the class is written against: a
// Spring Data repository names its entity only there.
func TestSupertypeTypeArgumentsAreReferences(t *testing.T) {
	em := mustRun(t, `
interface OrderRepository : JpaRepository<Order, Long>, Custom<Audit> {
    fun findByCustomerId(id: Long): List<Order>
}

class Plain : Base()
`)
	em.edge(t, model.EdgeReferences, "OrderRepository", "Order")
	em.edge(t, model.EdgeReferences, "OrderRepository", "Audit")
	em.noEdge(t, model.EdgeReferences, "OrderRepository", "Long")
	for _, e := range em.edges {
		if e.SourceQualified == "Plain" {
			t.Errorf("a supertype with no type arguments emitted %v", e)
		}
	}
}

// Class delegation (`: Repo<Order> by inner`) names its supertype too, and a
// function-type supertype names none; neither stops the walk.
func TestDelegatedAndFunctionSupertypes(t *testing.T) {
	em := mustRun(t, `
class Logged(inner: Repo<Order>) : Repo<Order> by inner

class Callback : () -> Unit {
    fun go() { run() }
}
`)
	em.edge(t, model.EdgeReferences, "Logged", "Order")
	em.edge(t, model.EdgeCalls, "Callback.go", "run")
}
