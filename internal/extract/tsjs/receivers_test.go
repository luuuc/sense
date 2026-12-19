package tsjs

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
)

// The pitch's example: a NestJS service whose dependency arrives as a
// constructor parameter property. The class holds the service, and a call
// through it binds to the service's method, not to any same-named method.
func TestConstructorParameterPropertyTypesTheReceiver(t *testing.T) {
	r := parseTS(t, `@Injectable()
export class OrdersService {
  constructor(private readonly payments: PaymentsService) {}
  charge(o: Order) { return this.payments.capture(o.total); }
}
`, "orders.service.ts")

	if findEdg(r, "OrdersService", "PaymentsService", "composes") == nil {
		t.Error("missing composes OrdersService -> PaymentsService")
	}
	e := findEdg(r, "OrdersService.charge", "PaymentsService.capture", "calls")
	if e == nil {
		t.Fatalf("missing calls OrdersService.charge -> PaymentsService.capture; edges: %+v", r.edges)
	}
	if e.Confidence != extract.ConfidenceStatic {
		t.Errorf("typed receiver confidence = %v, want %v", e.Confidence, extract.ConfidenceStatic)
	}
	if findEdg(r, "OrdersService.charge", "payments.capture", "calls") != nil {
		t.Error("the bare-text edge must be replaced, not emitted alongside the typed one")
	}
}

func TestTypedFieldsAreHoldersAndReceivers(t *testing.T) {
	r := parseTS(t, `class Worker {
  private readonly logger: Logger;
  private repo = new Repo();
  private q?: Queue<Job>;
  private count: number;
  run() {
    this.logger.log("x");
    this.repo.find();
    this.q.add(1);
  }
}
`, "worker.ts")

	for _, held := range []string{"Logger", "Repo", "Queue"} {
		if findEdg(r, "Worker", held, "composes") == nil {
			t.Errorf("missing composes Worker -> %s", held)
		}
	}
	if findEdg(r, "Worker", "number", "composes") != nil {
		t.Error("a primitive field type is not a holder")
	}
	for _, target := range []string{"Logger.log", "Repo.find", "Queue.add"} {
		if findEdg(r, "Worker.run", target, "calls") == nil {
			t.Errorf("missing calls Worker.run -> %s; edges: %+v", target, r.edges)
		}
	}
}

func TestParametersAndLocalsTypeTheReceiver(t *testing.T) {
	r := parseTS(t, `class Job {
  constructor(private readonly payments: PaymentsService) {}
  run(o: Order, payments: Ledger) {
    o.total();
    const r = new Repo();
    r.save();
    const s: Svc = make();
    s.go();
    payments.post();
    this.payments.capture();
  }
}
`, "job.ts")

	for _, target := range []string{"Order.total", "Repo.save", "Svc.go", "Ledger.post", "PaymentsService.capture"} {
		if findEdg(r, "Job.run", target, "calls") == nil {
			t.Errorf("missing calls Job.run -> %s; edges: %+v", target, r.edges)
		}
	}
}

func TestNewExpressionCallsTheClass(t *testing.T) {
	r := parseTS(t, `function build() { return new Builder(); }
`, "build.ts")
	if findEdg(r, "build", "Builder", "calls") == nil {
		t.Errorf("missing calls build -> Builder; edges: %+v", r.edges)
	}
}

func TestUntypedReceiverIsUnchanged(t *testing.T) {
	r := parseTS(t, `class C {
  run(x) { x.go(); }
}
`, "c.ts")
	e := findEdg(r, "C.run", "x.go", "calls")
	if e == nil {
		t.Fatalf("missing bare-text calls C.run -> x.go; edges: %+v", r.edges)
	}
	if e.Confidence != extract.ConfidenceUnresolved {
		t.Errorf("untyped receiver confidence = %v, want %v", e.Confidence, extract.ConfidenceUnresolved)
	}
}

func TestJavaScriptGetsNewButNoTypedHolders(t *testing.T) {
	r := parseJS(t, `class W {
  repo = new Repo();
  run() { this.repo.find(); return new Other(); }
}
`, "w.js")
	if findEdg(r, "W.run", "Other", "calls") == nil {
		t.Errorf("missing calls W.run -> Other; edges: %+v", r.edges)
	}
	if findEdg(r, "W", "Repo", "composes") == nil {
		t.Error("a field initialised with new X() is a holder in JS too")
	}
	if findEdg(r, "W.run", "Repo.find", "calls") == nil {
		t.Errorf("missing calls W.run -> Repo.find; edges: %+v", r.edges)
	}
}

func TestReceiverEdgeCasesStayUntyped(t *testing.T) {
	r := parseTS(t, `class Node {
  next: Node;
  constructor(private readonly store: Store, plain: Plain) {}
  run() {
    const m = new ns.Mod();
    m.go();
    plain.x();
    [1].map(v => v.y());
  }
}
`, "node.ts")

	if findEdg(r, "Node", "Node", "composes") != nil {
		t.Error("a class holding its own type is not a holder edge")
	}
	if findEdg(r, "Node", "Plain", "composes") != nil {
		t.Error("a constructor parameter without a modifier is not a field")
	}
	if findEdg(r, "Node", "Store", "composes") == nil {
		t.Error("missing composes Node -> Store")
	}
	for _, bare := range []string{"m.go", "plain.x", "v.y"} {
		if findEdg(r, "Node.run", bare, "calls") == nil {
			t.Errorf("missing bare-text calls Node.run -> %s; edges: %+v", bare, r.edges)
		}
	}
}

func TestJavaScriptParametersAreUntyped(t *testing.T) {
	r := parseJS(t, `function f(a, b) { a.go(); }
`, "f.js")
	if findEdg(r, "f", "a.go", "calls") == nil {
		t.Errorf("missing bare-text calls f -> a.go; edges: %+v", r.edges)
	}
}

// `this` is typed as the enclosing class: `this.entity()` names
// EntityService.entity, so it can never bind to a same-named top-level
// function in another package. A deeper untyped chain keeps its old text.
func TestThisCallsAreTypedByTheEnclosingClass(t *testing.T) {
	r := parseTS(t, `export class EntityService {
  entity() {}
  acquireLock() {
    this.entity();
    this.repo.archive();
    const f = () => this.entity();
  }
}
`, "entity.service.ts")
	for _, want := range [][2]string{
		{"EntityService.acquireLock", "EntityService.entity"},
	} {
		if findEdg(r, want[0], want[1], "calls") == nil {
			t.Errorf("missing calls %s -> %s; edges: %+v", want[0], want[1], r.edges)
		}
	}
	if findEdg(r, "EntityService.acquireLock", "entity", "calls") != nil {
		t.Error("this.entity() still emitted as the bare name entity")
	}
	if findEdg(r, "EntityService.acquireLock", "repo.archive", "calls") == nil {
		t.Errorf("an untyped this.<member>.m() chain must keep its text; edges: %+v", r.edges)
	}
}

// A JS built-in names the runtime, never a repo symbol: `new Error()` or a
// `Map` field must not become an edge that binds to a same-named component
// (amplication's Label.stories.tsx exports an `Error`). An imported name of
// the same spelling is the repo's own, and keeps its edge.
func TestBuiltinsAreNotCallsOrHolders(t *testing.T) {
	r := parseTS(t, `import { Event } from "./event";
class Cache {
  private seen: Map<string, number>;
  private at = new Date();
  private last: Event;
  fail() { throw new Error("x"); }
  emit() { return new Event(); }
}
`, "cache.ts")
	for _, target := range []string{"Error", "Date"} {
		if findEdg(r, "Cache.fail", target, "calls") != nil || findEdg(r, "Cache", target, "composes") != nil {
			t.Errorf("built-in %s must not be an edge; edges: %+v", target, r.edges)
		}
	}
	if findEdg(r, "Cache", "Map", "composes") != nil {
		t.Error("a Map field is not a holder")
	}
	if findEdg(r, "Cache.emit", "Event", "calls") == nil || findEdg(r, "Cache", "Event", "composes") == nil {
		t.Errorf("an imported Event is the repo's own and keeps its edges; edges: %+v", r.edges)
	}
}

// An arrow function's lone bare parameter (`x => ...`) has no parameter list
// and no type, so a call through it is never bound; the typed form is.
func TestBareArrowParameterIsUntyped(t *testing.T) {
	r := parseTS(t, `class Job { go() {} }
const typed = (x: Job) => { x.go(); };
const bare = x => { x.go(); };
`, "run.ts")
	if findEdg(r, "typed", "Job.go", "calls") == nil {
		t.Fatalf("control: the typed parameter should bind Job.go; edges: %+v", r.edges)
	}
	if findEdg(r, "bare", "Job.go", "calls") != nil {
		t.Errorf("an untyped parameter bound to Job.go; edges: %+v", r.edges)
	}
}

// A well-formed parse never hands these a nil body or a member without its
// fields; the guards keep a degenerate tree from crashing the walk.
func TestDegenerateNodesTypeNothing(t *testing.T) {
	root, source, done := parseEx(t, TypeScript{}, "const a = 1;\n")
	defer done()
	w, r := newWalker(root, source, "a.ts")
	if err := w.walkBodyEdges(nil, "a"); err != nil || len(r.edges) != 0 {
		t.Errorf("nil body: err %v, edges %+v", err, r.edges)
	}
	if got := w.typedTarget(firstNamed(root, "identifier"), receiverTypes{}); got != "" {
		t.Errorf("a non-member node typed as %q", got)
	}
}
