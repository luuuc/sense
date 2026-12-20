package rust

import (
	"errors"
	"testing"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// failingEmitter fails the first symbol or edge that matches, so a test can
// prove the walker stops and returns the emitter's error.
type failingEmitter struct {
	symbol     string
	edgeKind   string
	edgeTarget string
}

var errEmit = errors.New("emit failed")

func (f *failingEmitter) Symbol(s extract.EmittedSymbol) error {
	if s.Qualified == f.symbol {
		return errEmit
	}
	return nil
}

func (f *failingEmitter) Edge(e extract.EmittedEdge) error {
	if string(e.Kind) == f.edgeKind && (f.edgeTarget == "" || e.TargetQualified == f.edgeTarget) {
		return errEmit
	}
	return nil
}

func extractWith(t *testing.T, src string, emit extract.Emitter) error {
	t.Helper()
	ex := Extractor{}
	p := sitter.NewParser()
	defer p.Close()
	if err := p.SetLanguage(ex.Grammar()); err != nil {
		t.Fatalf("SetLanguage: %v", err)
	}
	source := []byte(src)
	tree := p.Parse(source, nil)
	defer tree.Close()
	return ex.Extract(tree, source, "test.rs", emit)
}

// A failed write of a function or of its injected-state edge is returned,
// never swallowed: a half-written file must not look like a clean one.
func TestEmitterErrorsStopTheWalk(t *testing.T) {
	const handler = `
use axum::extract::State;

pub struct AppState;

pub async fn create_order(State(app): State<AppState>) {}
`
	if err := extractWith(t, handler, &failingEmitter{symbol: "create_order"}); !errors.Is(err, errEmit) {
		t.Errorf("function symbol failure: got %v, want errEmit", err)
	}
	if err := extractWith(t, handler, &failingEmitter{edgeKind: "composes"}); !errors.Is(err, errEmit) {
		t.Errorf("injected-state edge failure: got %v, want errEmit", err)
	}
	const router = `
use axum::{Router, routing::post};

pub fn router() -> Router {
    Router::new().route("/orders", post(create_order))
}

pub async fn create_order() {}
`
	if err := extractWith(t, router, &failingEmitter{edgeKind: "calls", edgeTarget: "create_order"}); !errors.Is(err, errEmit) {
		t.Errorf("route-handler edge failure: got %v, want errEmit", err)
	}
}
