package rust

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
)

// The route table is the only place an Axum handler is named: nothing calls
// `binds` or `list`, the router hands requests to them. Each handler a method
// router takes is a calls edge from the function that builds the router.
func TestAxumRoutesCallTheirHandlers(t *testing.T) {
	r := parse(t, `
use axum::{Router, routing::{get, post, on, MethodFilter}};
use axum::routing;
use crate::handlers;

pub fn routes() -> Router<AppState> {
    Router::new()
        .route("/binds", get(binds))
        .route("/items", get(list).post(create).delete(handlers::remove))
        .route("/scoped", routing::put(update))
        .route("/full", axum::routing::patch(patch_it))
        .route("/on", on(MethodFilter::GET, on_get))
        .route("/inline", get(|| async { "ok" }))
        .nest("/api", api_routes())
        .fallback(not_found)
}
`)
	for _, h := range []string{"binds", "list", "create", "update", "patch_it", "on_get", "not_found"} {
		e := findEdge(r, "routes", h, "calls")
		if e == nil {
			t.Errorf("no route edge routes -> %s", h)
			continue
		}
		if e.Confidence != extract.ConfidenceStatic {
			t.Errorf("%s: confidence %v, want static", h, e.Confidence)
		}
	}
	if e := findEdge(r, "routes", "handlers::remove", "calls"); e == nil || e.TargetImportPath != "crate::handlers::remove" {
		t.Errorf("scoped handler: got %+v, want crate::handlers::remove", e)
	}
	if findEdge(r, "routes", "api_routes", "calls") == nil {
		t.Error("nest keeps its ordinary call to the nested router")
	}
}

// Without an axum import, `get(key)` is a map lookup or anything else: no
// route edge. An Axum file's ordinary `.get(key)` on a map is not a route
// either, because its receiver is not a method router.
func TestNonRouteGetEmitsNoHandlerEdge(t *testing.T) {
	plain := parse(t, `
fn lookup(cache: &Cache, key: Key) {
    get(key);
}
`)
	if findEdge(plain, "lookup", "key", "calls") != nil {
		t.Error("get(key) outside an axum file must not name a handler")
	}
	withAxum := parse(t, `
use axum::routing::get;

fn lookup(map: &Registry, key: Key) {
    map.get(key);
    let r = get(handler);
    r.fallback(other);
}
`)
	if findEdge(withAxum, "lookup", "key", "calls") != nil {
		t.Error("map.get(key) in an axum file is not a route")
	}
	if findEdge(withAxum, "lookup", "handler", "calls") == nil {
		t.Error("get(handler) through axum's get is a route")
	}
}

// A handler's `State<T>` and `Extension<T>` parameters are what the router
// injects into it: the handler composes T, so composed_by on AppState lists
// the handlers that run on it.
func TestAxumHandlerComposesItsInjectedState(t *testing.T) {
	r := parse(t, `
use axum::extract::{State, Extension, Path};
use crate::app::AppState;

pub async fn create_order(
    State(app): State<AppState>,
    Extension(mailer): Extension<Arc<Mailer>>,
    Path(id): Path<u64>,
) {}

pub async fn by_type(state: State<AppState>) {}
`)
	for _, want := range [][2]string{{"create_order", "AppState"}, {"create_order", "Mailer"}, {"by_type", "AppState"}} {
		e := findEdge(r, want[0], want[1], "composes")
		if e == nil {
			t.Errorf("no composes %s -> %s", want[0], want[1])
			continue
		}
		if e.Confidence != extract.ConfidenceConvention {
			t.Errorf("%s -> %s: confidence %v, want convention", want[0], want[1], e.Confidence)
		}
	}
	if e := findEdge(r, "create_order", "AppState", "composes"); e != nil && e.TargetImportPath != "crate::app::AppState" {
		t.Errorf("AppState composes carries %q, want its use path", e.TargetImportPath)
	}
	for _, e := range r.edges {
		if e.Kind == "composes" && e.SourceQualified == "create_order" && e.TargetQualified == "u64" {
			t.Error("Path<u64> is not injected state")
		}
	}
}

// Outside an axum file, a type called State is just a type.
func TestStateParamOutsideAxumComposesNothing(t *testing.T) {
	r := parse(t, `
fn step(s: State<Machine>) {}
`)
	if findEdge(r, "step", "Machine", "composes") != nil {
		t.Error("State<T> without axum is not injected state")
	}
}

// Shapes that name no handler or no repo state emit nothing: a turbofish
// router call, a call on a non-router, std or multi-argument state, and an
// attribute among the parameters.
func TestAxumShapesThatNameNothing(t *testing.T) {
	r := parse(t, `
use axum::routing::get;
use axum::extract::State;

pub fn routes() -> Router {
    Router::new()
        .route("/a", get::<Body>(turbo))
        .route("/b", build(x).post(not_a_router))
}

pub async fn handler(
    #[allow(unused)] State(name): State<String>,
    pair: State<A, B>,
) {}
`)
	for _, gone := range []string{"turbo", "not_a_router"} {
		if findEdge(r, "routes", gone, "calls") != nil {
			t.Errorf("%s is not a handler a method router takes", gone)
		}
	}
	for _, e := range r.edges {
		if e.Kind == "composes" && e.SourceQualified == "handler" {
			t.Errorf("handler composes %s; std and two-argument state name no repo type", e.TargetQualified)
		}
	}
}
