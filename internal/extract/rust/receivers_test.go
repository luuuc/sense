package rust

import "testing"

// findCall returns the calls edge from source whose target text is target.
func findCall(t *testing.T, r *recorder, source, target string) {
	t.Helper()
	if findEdge(r, source, target, "calls") == nil {
		t.Fatalf("no calls edge %s -> %s; edges: %+v", source, target, r.edges)
	}
}

// The pitch's shape: an Axum handler reaches a trait object through a
// State extractor and a struct field. The field lives on AppState, which is
// usually in another file, so the extractor hands the chain to the resolver.
func TestAxumStateFieldChainCall(t *testing.T) {
	r := parse(t, `
pub struct AppState {
    pub orders: Arc<dyn OrderRepo>,
}

async fn create_order(State(app): State<AppState>, Json(req): Json<NewOrder>) {
    app.orders.insert(&req).await;
    req.validate();
}
`)
	e := findEdge(r, "create_order", "app.orders.insert", "calls")
	if e == nil {
		t.Fatalf("no chain call edge; edges: %+v", r.edges)
	}
	if e.FieldChain != "AppState.orders" {
		t.Errorf("FieldChain = %q, want AppState.orders", e.FieldChain)
	}
	findCall(t, r, "create_order", "NewOrder::validate")

	held := findEdge(r, "AppState", "OrderRepo", "composes")
	if held == nil {
		t.Fatalf("AppState should compose the trait object it holds; edges: %+v", r.edges)
	}
	if held.Field != "orders" {
		t.Errorf("composes Field = %q, want orders", held.Field)
	}
}

func TestTypedParamReceivers(t *testing.T) {
	r := parse(t, `
fn run(repo: &PgOrderRepo, shared: Arc<dyn OrderRepo>, boxed: Box<Mailer>, n: u32) {
    repo.insert();
    shared.find();
    boxed.send();
    n.count_ones();
}
`)
	findCall(t, r, "run", "PgOrderRepo::insert")
	findCall(t, r, "run", "OrderRepo::find")
	findCall(t, r, "run", "Mailer::send")
	// A primitive receiver names no repo type: the surface text stays.
	findCall(t, r, "run", "n.count_ones")
}

func TestAnnotatedLetReceiver(t *testing.T) {
	r := parse(t, `
fn run() {
    let cache: Arc<Cache> = make();
    cache.get();
    let plain = make();
    plain.refresh();
}
`)
	findCall(t, r, "run", "Cache::get")
	findCall(t, r, "run", "plain.refresh")
}

func TestSelfFieldChainInImpl(t *testing.T) {
	r := parse(t, `
struct Service {
    repo: Arc<dyn OrderRepo>,
}

impl Service {
    fn place(&self) {
        self.repo.insert();
    }
}
`)
	e := findEdge(r, "Service::place", "self.repo.insert", "calls")
	if e == nil {
		t.Fatalf("no self chain edge; edges: %+v", r.edges)
	}
	if e.FieldChain != "Service.repo" {
		t.Errorf("FieldChain = %q, want Service.repo", e.FieldChain)
	}
}

func TestMethodParamReceiverInImpl(t *testing.T) {
	r := parse(t, `
impl Service {
    fn place(&self, mailer: &Mailer) {
        mailer.send();
    }
}
`)
	findCall(t, r, "Service::place", "Mailer::send")
}

func TestUntypedChainRootKeepsSurfaceText(t *testing.T) {
	r := parse(t, `
fn run() {
    let app = build();
    app.orders.record();
}
`)
	e := findEdge(r, "run", "app.orders.record", "calls")
	if e == nil {
		t.Fatalf("no edge; edges: %+v", r.edges)
	}
	if e.FieldChain != "" {
		t.Errorf("untyped root must not carry a chain, got %q", e.FieldChain)
	}
}

// Each parameter shape a handler writes either binds through its written type
// or keeps the surface text; none may guess.
func TestReceiverParameterShapes(t *testing.T) {
	r := parse(t, `
fn shapes(
    mut conn: Conn,
    Pair(a, b): Pair<X>,
    Path((id, slug)): Path<(u32, String)>,
    Plain(p): Plain,
    Wrap(w): Wrap<A, B>,
    shared: Arc<dyn Repo + Send>,
    page: Page<Item>,
    s: String,
    pair: (A, B),
    odd: Arc<Foo, Alloc>,
) {
    conn.query();
    a.x();
    id.y();
    p.z();
    w.v();
    shared.find();
    page.next();
    s.word_count();
    pair.swap();
    odd.run();
}
`)
	for _, target := range []string{
		"Conn::query", // mut binding
		"Repo::find",  // dyn Trait + Send: the first bound
		"Page::next",  // a generic that is not a pointer names itself
		// no written single type: surface text
		"a.x", "id.y", "p.z", "w.v", "s.word_count", "pair.swap", "odd.run",
	} {
		findCall(t, r, "shapes", target)
	}
}
