package java

import (
	"errors"
	"slices"
	"strings"
	"testing"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/grammars"
	"github.com/luuuc/sense/internal/model"
)

type rec struct {
	edges   []extract.EmittedEdge
	members []extract.JavaMember
}

func (r *rec) Symbol(extract.EmittedSymbol) error { return nil }
func (r *rec) Edge(e extract.EmittedEdge) error {
	r.edges = append(r.edges, e)
	return nil
}

func (r *rec) JavaMember(m extract.JavaMember) error {
	r.members = append(r.members, m)
	return nil
}

func parse(t *testing.T, src string) *sitter.Node {
	t.Helper()
	p := sitter.NewParser()
	t.Cleanup(p.Close)
	if err := p.SetLanguage(grammars.Java()); err != nil {
		t.Fatal(err)
	}
	tree := p.Parse([]byte(src), nil)
	t.Cleanup(tree.Close)
	return tree.RootNode()
}

func mustRun(t *testing.T, src string) *rec {
	t.Helper()
	em := &rec{}
	if err := Walk(parse(t, src), []byte(src), em); err != nil {
		t.Fatalf("Walk: %v", err)
	}
	return em
}

// edge asserts one edge of kind from source to target and returns it.
func (r *rec) edge(t *testing.T, kind model.EdgeKind, source, target string) extract.EmittedEdge {
	t.Helper()
	for _, e := range r.edges {
		if e.Kind == kind && e.SourceQualified == source && e.TargetQualified == target {
			return e
		}
	}
	t.Errorf("missing %s edge %s -> %s in %s", kind, source, target, r.dump())
	return extract.EmittedEdge{}
}

func (r *rec) noTarget(t *testing.T, targets ...string) {
	t.Helper()
	for _, e := range r.edges {
		for _, target := range targets {
			if e.TargetQualified == target {
				t.Errorf("unexpected %s edge %s -> %s", e.Kind, e.SourceQualified, target)
			}
		}
	}
}

func (r *rec) dump() string {
	out := ""
	for _, e := range r.edges {
		out += "\n  " + string(e.Kind) + " " + e.SourceQualified + " -> " + e.TargetQualified
	}
	return out
}

const calls, holds = model.EdgeCalls, model.EdgeComposes

// The pitch's example: a Spring service holds its collaborators, and a call
// through one names the field's declared type, not a bare verb.
func TestFieldsAreHeldAndTypeTheirReceivers(t *testing.T) {
	em := mustRun(t, `package shop;
public class OrderService {
  private final PaymentGateway payments;
  @Autowired private shop.audit.Trail trail;
  private final Ledger<Order> ledger = new JpaLedger();
  private String name; private int count; private OrderService next; private Line[] lines;

  public OrderService(PaymentGateway payments) { this.payments = payments; }

  public void place(Order o) {
    payments.charge(o.total());
    this.trail.log(o);
    ledger.post(o);
    name.strip();
  }
}`)
	for _, typ := range []string{"PaymentGateway", "shop.audit.Trail", "Ledger", "Line"} {
		em.edge(t, holds, "OrderService", typ)
	}
	em.noTarget(t, "String", "int", "OrderService", "String.strip", "name.strip")
	em.edge(t, calls, "OrderService", "JpaLedger") // created, not held
	for _, e := range em.edges {
		if e.Kind == holds && e.TargetQualified == "JpaLedger" {
			t.Error("the class a field is created as is said to be held")
		}
	}
	charge := em.edge(t, calls, "OrderService.place", "PaymentGateway.charge")
	if charge.Confidence != extract.ConfidenceStatic || charge.Line == nil || *charge.Line != 11 {
		t.Errorf("charge = %+v, want static confidence on line 11", charge)
	}
	em.edge(t, calls, "OrderService.place", "Order.total")
	em.edge(t, calls, "OrderService.place", "shop.audit.Trail.log")
	em.edge(t, calls, "OrderService.place", "Ledger.post")
}

// What a constructor takes and hands to its parent, or reads once, is a
// dependency no field of the class shows. A copy constructor's is not one.
func TestConstructorParametersAreHeld(t *testing.T) {
	em := mustRun(t, `class RedisDao<T extends Codec> extends BaseDao<T> {
  private final Clock clock;
  RedisDao(@Lazy shop.Props props, Clock clock, T codec, Hook... hooks) { super(props, codec); this.clock = clock; }
  RedisDao(RedisDao<T> other, BaseDao<T> base, String name, int n) { super(base); }
  void load(Query q) { }
}`)
	for _, typ := range []string{"shop.Props", "Clock", "Codec", "Hook"} {
		em.edge(t, holds, "RedisDao", typ)
	}
	em.noTarget(t, "RedisDao", "BaseDao", "String", "int", "Query")
	clocks := 0
	for _, e := range em.edges {
		if e.Kind == holds && e.TargetQualified == "Clock" {
			clocks++
		}
	}
	if clocks != 1 {
		t.Errorf("Clock held %d times, want once, by its field", clocks)
	}
}

func TestConstructorParametersOfUnindexedClassesAreNotHeld(t *testing.T) {
	em := mustRun(t, `class Shop { void run() { class Local { Local(Props p) { p.load(); } } } }`)
	em.noTarget(t, "Props")
	em.edge(t, calls, "Shop.run", "Props.load")
}

func TestRecordComponentsAreHeld(t *testing.T) {
	em := mustRun(t, `record Placed(@Valid Order order, int n) {
  Placed { order.check(); }
  long total() { return order.total(); }
}`)
	em.edge(t, holds, "Placed", "Order")
	em.edge(t, calls, "Placed", "Order.check")
	em.edge(t, calls, "Placed.total", "Order.total")
}

// Every way a method body names a variable with its type is a witness.
func TestLocalsAndParametersTypeTheirReceivers(t *testing.T) {
	em := mustRun(t, `class A {
  void m(final Pay p, Pay... many) {
    p.a1();
    var v = new Pay(); v.a2();
    Pay q = null, w = q; w.a3();
    var c = (Pay) o; c.a4();
    for (Pay l : many) l.a5();
    try (Pay r = open()) { r.a6(); } catch (Oops e) { e.a7(); }
    if (o instanceof Pay i && i.a8()) i.a9();
    switch (o) { case Pay s -> s.a10(); case Box(Pay b) -> b.a11(); default -> {} }
    run((Pay x) -> x.a12());
    new Pay().a13();
    ((Pay) o).a14();
    for (Pay f = p; ; ) f.a15();
  }
}`)
	for _, m := range []string{"a1", "a2", "a3", "a4", "a5", "a6", "a8", "a9", "a10", "a11", "a12", "a13", "a14", "a15"} {
		em.edge(t, calls, "A.m", "Pay."+m)
	}
	em.edge(t, calls, "A.m", "Oops.a7")
}

// A variable with no written type hides a field of its name, and a variable
// stops doing so at the end of its block.
func TestVariablesHideFieldsInTheirOwnBlockOnly(t *testing.T) {
	em := mustRun(t, `class A {
  Pay pay;
  void m() {
    { Other pay = null; pay.inner(); }
    pay.outer();
    list.each(pay -> pay.lambda());
    list.each((pay, b) -> pay.pair());
    { var pay = find(); pay.unknown(); this.pay.field(); }
    try { x(); } catch (E1 | E2 pay) { pay.union(); }
  }
}`)
	em.edge(t, calls, "A.m", "Other.inner")
	em.edge(t, calls, "A.m", "Pay.outer")
	em.edge(t, calls, "A.m", "Pay.field")
	em.noTarget(t, "Pay.lambda", "Pay.pair", "Pay.unknown", "Pay.union", "E1.union")
	if e := em.edge(t, calls, "A.m", "pay.unknown"); e.Confidence != extract.ConfidenceNameCollision {
		t.Errorf("untyped receiver at %v, want a name-collision guess", e.Confidence)
	}
}

// A type parameter names no class: its bound does, when it has one.
func TestTypeParametersStandForTheirBound(t *testing.T) {
	em := mustRun(t, `class A<D extends Dao<T>, T> {
  D dao; T item;
  <R extends Job> void m(R job) { dao.save2(); item.go(); job.start2(); }
}`)
	em.edge(t, holds, "A", "Dao")
	em.edge(t, calls, "A.m", "Dao.save2")
	em.edge(t, calls, "A.m", "Job.start2")
	em.noTarget(t, "D", "T", "T.go", "D.save2")
}

// A call with no receiver, this or super runs a method of the class: the one
// that declares it, or the one that may inherit it.
func TestOwnMethodsBindToTheirClass(t *testing.T) {
	em := mustRun(t, `import static util.Texts.slug;
class A extends Base {
  void m() { own(); this.own(); inherited(); super.m(); slug(); A.this.own(); }
  void own() {}
  class In { void k() { own(); mine(); lost(); this.mine(); } void mine() {} }
}
class Plain { void m() { stray(); super.hashCode(); } }`)
	for _, target := range []string{"A.own", "A.inherited", "Base.m", "util.Texts.slug"} {
		em.edge(t, calls, "A.m", target)
	}
	em.edge(t, calls, "A.In.k", "A.own")
	em.edge(t, calls, "A.In.k", "A.In.mine")
	em.edge(t, calls, "A.In.k", "A.lost")
	em.edge(t, calls, "Plain.m", "stray")
	em.noTarget(t, "A.slug", "own", "Plain.hashCode", "super.hashCode")
}

// A class imported whole with `import static` owns the names no class around
// the call has. Two such classes leave a guess: either may own the name.
func TestStaticStarImportsOwnTheRest(t *testing.T) {
	one := mustRun(t, `import static util.Texts.*;
class A { void m() { slug(); own(); } void own() {} }
class B extends Base { void m() { slug(); } }`)
	one.edge(t, calls, "A.m", "util.Texts.slug")
	one.edge(t, calls, "A.m", "A.own")
	one.edge(t, calls, "B.m", "B.slug")

	two := mustRun(t, `import static util.Texts.*;
import static util.Numbers.*;
class A { void m() { slug(); } }`)
	two.noTarget(t, "util.Texts.slug", "util.Numbers.slug")
	if got := two.edge(t, calls, "A.m", "slug").Confidence; got != extract.ConfidenceNameCollision {
		t.Errorf("confidence = %v, want a guess", got)
	}
}

// A static call keeps its written type; a call on an untyped value is a guess,
// or nothing for a name every codebase uses (decision 0003).
func TestStaticAndUntypedReceivers(t *testing.T) {
	em := mustRun(t, `class A {
  void m() {
    Money.of2(1); Outer.Inner.s(); a.b.Money.parse2();
    ghost.vanish(); chain().next2(); "x".strip2(); Pay.class.scan2(); Holder.it.jump();
    ghost.add(1); chain().get();
  }
}`)
	for _, target := range []string{"Money.of2", "Outer.Inner.s", "a.b.Money.parse2"} {
		if e := em.edge(t, calls, "A.m", target); e.Confidence != extract.ConfidenceStatic {
			t.Errorf("%s at %v, want static", target, e.Confidence)
		}
	}
	for _, target := range []string{"ghost.vanish", "chain().next2", "Holder.it.jump"} {
		if e := em.edge(t, calls, "A.m", target); e.Confidence != extract.ConfidenceNameCollision {
			t.Errorf("%s at %v, want a guess", target, e.Confidence)
		}
	}
	em.noTarget(t, "ghost.add", "chain().get", `"x".strip2`, "Pay.class.scan2")
}

func TestMethodReferencesAreCalls(t *testing.T) {
	em := mustRun(t, `class A extends Base { Pay pay;
  void m() { run(pay::charge); run(Pay::refund); run(this::own); run(super::up); run(Pay::new); run(this.pay::hold); }
  void own() {} }`)
	for _, target := range []string{"Pay.charge", "Pay.refund", "A.own", "Base.up", "Pay.hold"} {
		em.edge(t, calls, "A.m", target)
	}
	em.noTarget(t, "Pay.new")
}

// Initializers run when the class does, so the class is their caller.
func TestInitializersBelongToTheClass(t *testing.T) {
	em := mustRun(t, `class A { Pay pay;
  static { boot(); }
  { pay.init2(); }
  Runnable r = () -> pay.run2();
  static void boot() {}
}
interface I { Pay P = Pay.make(); default void d() { P.go(); help(); } private void help() {} }
enum E { ONE { void f() { g(); } }, TWO(Pay.make()); void g() {} }`)
	em.edge(t, calls, "A", "A.boot")
	em.edge(t, calls, "A", "Pay.init2")
	em.edge(t, calls, "A", "Pay.run2")
	em.edge(t, holds, "I", "Pay")
	em.edge(t, calls, "I.d", "Pay.go")
	em.edge(t, calls, "I.d", "I.help")
	em.edge(t, calls, "E.f", "E.g")
	em.edge(t, calls, "E", "Pay.make")
}

// The generic pass indexes no class written inside a method, so what one
// calls belongs to that method. In a field, it indexes the methods of an
// anonymous class under the class that holds the field.
func TestClassesInsideCode(t *testing.T) {
	em := mustRun(t, `class A { Pay pay;
  void m() {
    run(new Task() { Pay own; void go() { pay.a(); own.b(); this.step(); step(); this.fin(); outer(); } void step() {} });
    class Loc extends Base { void k() { pay.c(); this.up(); super.up2(); } }
  }
  void outer() {}
  Task t = new Task() { public void go() { pay.d(); tick(); } void tick() {} };
}`)
	for _, target := range []string{"Pay.a", "Pay.b", "Task.fin", "A.outer", "Pay.c", "Base.up", "Base.up2"} {
		em.edge(t, calls, "A.m", target)
	}
	em.noTarget(t, "Task.step", "step", "A.step")
	em.edge(t, calls, "A.go", "Pay.d")
	em.edge(t, calls, "A.go", "A.tick")
}

// `new Pay()` calls the class, whoever's code it stands in: a class inside a
// method is no symbol, and neither is a library type every file sees.
func TestCreationsCallTheClass(t *testing.T) {
	em := mustRun(t, `class A {
  Pay held = new Pay();
  Pay m() { new Shop.Till<Coin>(new Coin()).open(); return new Task() { void go() { new Late(); } }; }
  void n() { run(Slip::new); run(shop.Deep::new); run(int[]::new); run(Pile[]::new); new Pile[3]; new String("x"); new int[2]; }
  static A make() { return new A(); }
  static final A ONE = new A();
  static class In { static final In TWO = new In(); In copy() { return new In(); } }
}`)
	em.edge(t, calls, "A", "Pay")
	em.edge(t, calls, "A.In.copy", "In")
	for _, target := range []string{"Shop.Till", "Coin", "Task", "Late"} {
		em.edge(t, calls, "A.m", target)
	}
	em.edge(t, calls, "A.n", "Slip")
	em.edge(t, calls, "A.n", "shop.Deep")
	em.edge(t, calls, "A.make", "A")
	em.noTarget(t, "Pile", "String", "int", "")
	for _, e := range em.edges {
		if e.SourceQualified == e.TargetQualified || e.SourceQualified == "A.In" {
			t.Errorf("%s is said to call itself", e.SourceQualified)
		}
		if e.Kind == calls && e.TargetQualified == "Slip" && e.Confidence != extract.ConfidenceStatic {
			t.Errorf("Slip::new at %v, want certain", e.Confidence)
		}
	}
}

// Unfinished code still indexes what it says, and never crashes.
func TestBrokenAndEmptySource(t *testing.T) {
	for _, src := range []string{"", "class", "class A {", "class A { void m() { x. } }", "void m() { go(); }", "class A { void m( { pay::; } int"} {
		mustRun(t, src)
	}
	if err := Walk(nil, nil, &rec{}); err != nil {
		t.Errorf("nil root: %v", err)
	}
}

// The grammar lets a comment sit between any two parts of the code.
func TestCommentsHideNothing(t *testing.T) {
	em := mustRun(t, `class A<T extends /* c */ Job> extends /* c */ Base {
  A(/* c */ Pay p) { p.a(); }
  void m(T job) {
    job.b(); (/* c */ (Pay) o).c(); run(o::/* c */d2); run(Pay::/* c */new); super.e();
    try { x(); } catch (/* c */ Oops e) { e.f(); }
  }
}`)
	em.edge(t, calls, "A.A", "Pay.a")
	for _, target := range []string{"Job.b", "Pay.c", "o.d2", "Base.e", "Oops.f"} {
		em.edge(t, calls, "A.m", target)
	}
}

// A class inside a method is no symbol, so a call to a method it declares
// says nothing, whichever way it is written. The rest still counts.
func TestCallsThatNameNothingIndexed(t *testing.T) {
	em := mustRun(t, `class A implements I {
  void m() {
    class Loc { void k() { this.k2(); Loc.this.k2(); this.gone(); } void k2() {} }
    I.super.m(); Other.this.m(); inst.isOf(o instanceof Pay); this.lazy.go(); ((a + b)).go2();
    list.each(() -> tick());
  }
}`)
	em.edge(t, calls, "A.m", "I.m")
	em.edge(t, calls, "A.m", "A.tick")
	em.edge(t, calls, "A.m", "this.lazy.go")
	em.noTarget(t, "k2", "A.k2", "Loc.k2", "gone", "Loc.gone", "Other.m", "I.super.m")
}

type failing struct {
	rec
	after int
}

func (f *failing) Edge(extract.EmittedEdge) error {
	if f.after == 0 {
		return errors.New("boom")
	}
	f.after--
	return nil
}

// An emitter failure stops the walk wherever it happens.
func TestEmitterErrorsStopTheWalk(t *testing.T) {
	src := `class A { Pay pay = Pay.make();
  void m(Pay p) { p.a(); var v = p.b(); run(new T() { void k() { p.c(); } }); class L { void z() { p.d(); } } }
  class In extends Of<Pay> { Pay q; In(Till till) { } } }`
	total := len(mustRun(t, src).edges)
	if total < 7 {
		t.Fatalf("only %d edges, the test covers too little", total)
	}
	for i := range total {
		if err := Walk(parse(t, src), []byte(src), &failing{after: i}); err == nil {
			t.Errorf("a failure at edge %d was swallowed", i)
		}
	}
}

// A field the class does not declare may be its parent's, which another file
// holds: the call says where to look, and stays a guess until it is found.
func TestCallsThroughAnInheritedFieldNameTheClassThatInheritsIt(t *testing.T) {
	em := mustRun(t, `class AssetController extends BaseController {
  private Clock clock;
  void a() { assets.archive(); this.assets.save(); clock.archive(); assets.stream().forEach(assets::purge); }
  void b(Trail assets) { assets.log(); }
  class Row { void c() { assets.close(); } }
  void d() { run(new Task() { public void go() { assets.drop(); } }); }
}
class Loner { void e() { assets.archive(); assets.save(); } }`)
	chains := map[string]string{}
	for _, e := range em.edges {
		if e.FieldChain != "" {
			chains[e.SourceQualified+" "+e.TargetQualified] = e.FieldChain
			if e.Confidence != extract.ConfidenceNameCollision {
				t.Errorf("%s -> %s at %v before the field is found", e.SourceQualified, e.TargetQualified, e.Confidence)
			}
		}
	}
	const chain = "AssetController>assets"
	for call, want := range map[string]string{
		"AssetController.a assets.archive": chain, "AssetController.a assets.purge": chain, "AssetController.d assets.drop": chain,
		// A common name does not repeat the receiver, which can be a long one.
		"AssetController.a save": chain, "AssetController.a stream": chain, "AssetController.Row.c close": chain,
		"AssetController.a forEach": chain + ">stream()",
	} {
		if chains[call] != want {
			t.Errorf("%s: chain %q, want %q", call, chains[call], want)
		}
		delete(chains, call)
	}
	if len(chains) != 0 {
		t.Errorf("unexpected chains %v", chains)
	}
	em.edge(t, calls, "AssetController.b", "Trail.log")
	em.edge(t, calls, "Loner.e", "assets.archive")
	em.noTarget(t, "assets.save") // a common name on an unknown receiver
}

// A receiver that is a call has the type the method returns, which its class
// may declare in another file.
func TestCallsOnWhatAMethodReturnsCarryTheWayThere(t *testing.T) {
	em := mustRun(t, `class Node extends Base {
  private Context ctx;
  Owners owners() { return null; }
  void a() { ctx.getOwners().change(); }
  void b() { var o = ctx.getOwners(); o.change(); }
  void c() { owners().change(); }
  void d() { (ctx.getOwners()).find().change(); }
  void e() { Registry.open().change(); new Context().getOwners().change(); }
  void f() { for (var o : ctx.all()) { o.change(); } }
  void g() { "x".trim().change(); String.valueOf(1).change(); unknown.go().change(); }
  void h() { this.owners().change(); super.owners().change(); }
  void i() { run(Registry.Entry::change); }
}`)
	got := map[string][]string{}
	for _, e := range em.edges {
		if e.Kind == calls && strings.HasSuffix(e.TargetQualified, "change") {
			got[e.SourceQualified] = append(got[e.SourceQualified], e.FieldChain)
		}
	}
	want := map[string][]string{
		"Node.a": {"Context>getOwners()"}, "Node.b": {"Context>getOwners()"}, "Node.c": {"Node>owners()"},
		"Node.d": {"Context>getOwners()>find()"}, "Node.e": {"Registry>open()", "Context>getOwners()"},
		"Node.f": {""}, "Node.g": {"", "", "Node>unknown>go()"}, // perhaps a field of Base
		"Node.h": {"Node>owners()", "Base>owners()"}, "Node.i": {""},
	}
	for source, chains := range want {
		if !slices.Equal(got[source], chains) {
			t.Errorf("%s: chains %q, want %q", source, got[source], chains)
		}
	}
	em.edge(t, calls, "Node.i", "Registry.Entry.change")
}

// What other files reach: the fields a subclass sees, what each method returns,
// and the accessors Lombok and records leave out of the source.
func TestMembersOtherFilesReachCarryTheirType(t *testing.T) {
	em := mustRun(t, `class BaseController<T extends Item> {
  @Autowired protected AssetService assets, archive;
  private Clock clock;
  @Getter private Trail trail;
  T item() { return null; }
  <R> R any() { return null; }
  void none() { }
  String text() { return ""; }
  Order find(int id) { return null; }
  Order find(String name) { return null; }
  protected int count;
  Order load(int id) { return null; }
  Trail load(String name) { return null; }
}
@lombok.Data class Row { private Order order; private static Clock clock; private Trail trail; Order getTrail() { return null; } }
record Placed(Order order, int count) { }`)
	var got []string
	for _, m := range em.members {
		got = append(got, m.Class+" "+m.Name+" "+m.Type)
	}
	want := []string{
		"BaseController item() Item", "BaseController find() Order", "BaseController load() ",
		"BaseController assets AssetService", "BaseController archive AssetService", "BaseController getTrail() Trail", "BaseController count ",
		"Row getTrail() Order", "Row getOrder() Order",
		"Placed order() Order",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// An emitter that keeps no members still gets the links.
func TestMembersAreOptional(t *testing.T) {
	const src = `class A { B b() { return null; } class C { D d() { return null; } } void e(F f) { f.go(); } }`
	em := &rec{}
	if err := Walk(parse(t, src), []byte(src), struct{ extract.Emitter }{em}); err != nil || len(em.edges) == 0 {
		t.Errorf("%d links, err %v", len(em.edges), err)
	}
	full := errors.New("full")
	if err := Walk(parse(t, src), []byte(src), failingMembers{&rec{}, full}); !errors.Is(err, full) {
		t.Errorf("err = %v, want the emitter's", err)
	}
}

type failingMembers struct {
	*rec
	err error
}

func (f failingMembers) JavaMember(extract.JavaMember) error { return f.err }

// A collection is held for what is in it. `@OneToMany Set<Line>` is the only
// place an order names its lines, and Spring hands a List<Handler> every bean.
func TestCollectionsHoldTheirElements(t *testing.T) {
	em := mustRun(t, `class Order<K extends Key> extends Base {
  @OneToMany private Set<@Valid Line> lines;
  private final Map<UUID, List<shop.Payment>> payments = new HashMap<>();
  java.util.Queue<Session> sessions; Optional<Note> note; Collection<Tag[]> tags;
  List<K> keys; List<String> names; List<?> any; Queue own; Page<Row> page; Map<Broken> broken;
  Order(List<Handler> handlers, Set<Line> lines) { super(handlers); lines.clear(); }
}`)
	for _, typ := range []string{"Line", "shop.Payment", "Session", "Note", "Tag", "Key", "Handler", "Page", "Queue"} {
		em.edge(t, holds, "Order", typ)
	}
	em.noTarget(t, "Set", "Map", "List", "Optional", "Collection", "String", "UUID", "Row", "Broken")
	n := 0
	for _, e := range em.edges {
		if e.Kind == holds && e.TargetQualified == "Line" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("Line held %d times, want once, by its field", n)
	}
	em.edge(t, calls, "Order.Order", "Set.clear")
}

// `JpaRepository<Order, Long>` is the only place a Spring Data repository names
// its entity. A class refers to every type its parents are written with.
func TestParentsTypeArgumentsAreReferences(t *testing.T) {
	em := mustRun(t, `interface OrderRepository extends JpaRepository<Order, Long>, Export<shop.Order>, Plain { }
class OrderDao<T extends Row> extends Dao<@NotNull Line, T> implements Loader<List<? extends Item>, OrderDao>, Sink<?> { }
record Total(int n) implements Sum<Money> { }
enum Unit implements Named<Label> { KG }
class Host { void run() { class Local extends Task<Hidden> { } } }`)
	for _, want := range [][2]string{
		{"OrderRepository", "Order"}, {"OrderRepository", "shop.Order"}, {"OrderDao", "Line"},
		{"OrderDao", "Item"}, {"Total", "Money"}, {"Unit", "Label"},
	} {
		if e := em.edge(t, model.EdgeReferences, want[0], want[1]); e.Confidence != extract.ConfidenceStatic || e.Line == nil {
			t.Errorf("%v = %+v, want static confidence and a line", want, e)
		}
	}
	em.noTarget(t, "Long", "List", "JpaRepository", "Plain", "OrderDao", "Hidden", "")
}

// Shapes that name no type of the repo. None stops the walk, and a parameter
// still hides the field of its name.
func TestShapesThatNameNoType(t *testing.T) {
	em := mustRun(t, `class Shop {
  @Getter /* why */ private Cart cart;
  Cart[] carts() { return fill(Cart[]::new, Box<Cart>::new); }
  void open(int... cart) { cart.close(); }
  void close(Object o) { if (o instanceof int cart) cart.pay(); (/* gone */).leave(); }
}
record Price(int cents) { Price { check(); } }`)
	for _, e := range em.edges {
		if e.Kind != model.EdgeCalls {
			continue
		}
		if e.TargetQualified == "Cart" || strings.HasPrefix(e.TargetQualified, "Cart.") {
			t.Errorf("%s calls %s: an array creates no Cart, and an int is none", e.SourceQualified, e.TargetQualified)
		}
	}
	em.edge(t, model.EdgeComposes, "Shop", "Cart")
	em.edge(t, model.EdgeCalls, "Shop.carts", "Box")
	if !slices.ContainsFunc(em.members, func(m extract.JavaMember) bool { return m.Name == "getCart()" && m.Type == "Cart" }) {
		t.Errorf("members %+v miss getCart(): the comment hid the annotation", em.members)
	}
}

// A file is scanned as it is being typed. A crash on it loses the links of the
// whole file, so what is left of the class is still read.
func TestHalfWrittenCodeKeepsTheRest(t *testing.T) {
	for name, src := range map[string]string{
		"a variable outside any class": `Cart cart = null; this.cart.pay(); class Shop { Cart cart; void open() { cart.pay(); } }`,
		"a Lombok field without name":  `@Data class Shop { private int = null; Cart cart; void open() { cart.pay(); } }`,
		"a call without name":          `class Shop { Cart cart; void open() { cart.pay(); } void m(T t) { t.<X>(this::go = o()) { } catch (E e) { e. } }`,
		"a var without value":          `class Shop { Cart cart; void open() { cart.pay(); var x; x.go(); } }`,
	} {
		t.Run(name, func(t *testing.T) { mustRun(t, src).edge(t, model.EdgeCalls, "Shop.open", "Cart.pay") })
	}
}
