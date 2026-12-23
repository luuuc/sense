package swift

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// recorder keeps what a file emits as "kind qualified visibility" and
// "kind source->target@confidence" lines, and fails on emission failAt.
type recorder struct {
	symbols, edges []string
	failAt, seen   int
}

var errEmit = errors.New("emit failed")

func (r *recorder) tick() error {
	r.seen++
	if r.seen == r.failAt {
		return errEmit
	}
	return nil
}

func (r *recorder) Symbol(s extract.EmittedSymbol) error {
	r.symbols = append(r.symbols, fmt.Sprintf("%s %s %s", s.Kind, s.Qualified, s.Visibility))
	return r.tick()
}

func (r *recorder) Edge(e extract.EmittedEdge) error {
	r.edges = append(r.edges, fmt.Sprintf("%s %s->%s@%.1f", e.Kind, e.SourceQualified, e.TargetQualified, e.Confidence))
	return r.tick()
}

func run(t *testing.T, src string, emit extract.Emitter) error {
	t.Helper()
	p := sitter.NewParser()
	defer p.Close()
	if err := p.SetLanguage(Extractor{}.Grammar()); err != nil {
		t.Fatal(err)
	}
	tree := p.Parse([]byte(src), nil)
	defer tree.Close()
	return Extractor{}.Extract(tree, []byte(src), "a.swift", emit)
}

// parse runs src through emit, which must not fail.
func parse(t *testing.T, src string, emit extract.Emitter) {
	t.Helper()
	if err := run(t, src, emit); err != nil {
		t.Fatal(err)
	}
}

func extracted(t *testing.T, src string) *recorder {
	t.Helper()
	r := &recorder{}
	if err := run(t, src, r); err != nil {
		t.Fatal(err)
	}
	return r
}

func calls(r *recorder) []string {
	var out []string
	for _, e := range r.edges {
		if c, ok := strings.CutPrefix(e, "calls "); ok {
			out = append(out, c)
		}
	}
	return out
}

func equal(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestDeclarationsAndVisibility(t *testing.T) {
	r := extracted(t, `
open class Shop { fileprivate struct Cart { func add() {} } }
extension Shop.Cart { package func total() -> Int { 0 } }
private extension Shop { func seal() {}; public func open() {} }
extension [Int] { func sum() {} }
var version: String { "1" }
let stored = 1
func `+"`default`"+`() {}
`)
	equal(t, r.symbols,
		"class Shop public",
		"class Shop.Cart private",
		"method Shop.Cart.add internal",
		"method Shop.Cart.total internal",
		"method Shop.seal private",
		"method Shop.open public",
		"function version internal",
		"function default internal")
}

func TestExtensionConformanceBelongsToTheExtendedType(t *testing.T) {
	r := extracted(t, `extension Shop: Sendable, Store<Order>.Delegate {}`)
	equal(t, r.symbols)
	equal(t, r.edges, "inherits Shop->Sendable@1.0", "inherits Shop->Store.Delegate@1.0")
}

func TestCallTargets(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"function", `seed()`, "seed@1.0"},
		{"constructor", `Order(id: 1)`, "Order@1.0"},
		{"explicit init", `Order.init(id: 1)`, "Order@1.0"},
		{"generic constructor", `Store<Order>()`, "Store@1.0"},
		{"own method", `self.seed()`, "Shop.seed@1.0"},
		{"own static method", `Self.make()`, "Shop.make@1.0"},
		{"own constructor", `Self.init()`, "Shop@1.0"},
		{"static method", `Router.go()`, "Router.go@1.0"},
		{"nested type", `Shop.Cart()`, "Shop.Cart@1.0"},
		{"nested static method", `Shop.Cart.make()`, "Shop.Cart.make@1.0"},
		{"through a singleton", `Router.shared.go()`, "Router.go@1.0"},
		{"untyped receiver", `make().archive()`, "archive@0.3"},
		{"closure argument", `$0.archive()`, "archive@0.3"},
		{"super", `super.archive()`, "archive@0.3"},
		{"implicit member", `.archive()`, "archive@0.3"},
		{"untyped common name", `$0.map()`, ""},
		{"subscript", `orders[0]`, ""},
		{"immediately called closure", `{ 1 }()`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := calls(extracted(t, "class Shop { func f() { "+tc.body+" } }"))
			if tc.want == "" {
				equal(t, got)
				return
			}
			if !slices.Contains(got, "Shop.f->"+tc.want) {
				t.Errorf("want %q in %q", tc.want, got)
			}
		})
	}
}

// Every part of a type that runs code gives its calls to a symbol: a
// computed property to itself, anything unnamed to the type.
func TestCallsOutsideFunctions(t *testing.T) {
	r := extracted(t, `
class Shop {
  var total: Int { get { a() } set { b() } }
  var name: String = c() { didSet { d() } }
  lazy var cart: Cart = { e() }()
  init() { f() }
  deinit { g() }
  subscript(i: Int) -> Int { h() }
  static func == (l: Shop, r: Shop) -> Bool { i() }
  func outer() { func inner() { j() }; struct Local { func k() { l() } } }
#if os(iOS)
  func m() { n() }
#endif
}
func == (l: Shop, r: Shop) -> Bool { q() }
o()
#Preview { p() }
`)
	equal(t, calls(r),
		"Shop.total->a@1.0", "Shop.total->b@1.0", "Shop->c@1.0", "Shop->d@1.0",
		"Shop->e@1.0", "Shop->f@1.0", "Shop->g@1.0", "Shop->h@1.0", "Shop->i@1.0",
		"Shop.outer->j@1.0", "Shop.m->n@1.0")
}

// The grammar has no rule for an attribute on a #Preview, and marks it as an
// error. The view before it and the one after it must both survive.
func TestAvailabilityOnAPreviewLosesNoView(t *testing.T) {
	r := extracted(t, `
struct A: View { var body: some View { Row() } }
@available(iOS 18, *)
#Preview { A() }
struct B: View { var body: some View { A() } }
`)
	equal(t, r.symbols, "class A internal", "method A.body internal", "class B internal", "method B.body internal")
	equal(t, calls(r), "A.body->Row@1.0", "B.body->A@1.0")
}

func TestEmitterErrorStopsTheWalk(t *testing.T) {
	src := `
import SwiftUI
struct A: View {
  let b: B, c: (B) -> Void
  var body: some View { Row(); Store<Int>(); header; b.d; x[0]; y(b.e()) { z() } }
  func f() { let q = r(); if let s { t() }; if u { v() } }
}
extension A { init() { g() } }
enum E { case h(I) }
`
	total := &recorder{}
	if err := run(t, src, total); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= total.seen; i++ {
		if err := run(t, src, &recorder{failAt: i}); !errors.Is(err, errEmit) {
			t.Errorf("emission %d: got %v, want the emitter's error", i, err)
		}
	}
}

func TestExtractorIdentity(t *testing.T) {
	e := extract.ForExtension(".swift")
	if e == nil || e.Language() != "swift" || e.Tier() != extract.TierStandard {
		t.Fatalf("registered extractor = %#v", e)
	}
	if err := e.Extract(nil, nil, "", nil); err != nil {
		t.Errorf("nil tree: %v", err)
	}
}

// A symbol is cited by its first line, and Swift stacks attributes above the
// declaration: the line must be the one that names it.
func TestSymbolLineSkipsAttributes(t *testing.T) {
	var lines []int
	emit := lineRecorder(func(s extract.EmittedSymbol) { lines = append(lines, s.LineStart) })
	src := "@MainActor\n@Observable\npublic final class Shop {\n  @ViewBuilder\n  var body: some View { Row() }\n}\n"
	parse(t, src, emit)
	if !slices.Equal(lines, []int{3, 5}) {
		t.Errorf("symbol lines = %v, want [3 5]", lines)
	}
}

type lineRecorder func(extract.EmittedSymbol)

func (f lineRecorder) Symbol(s extract.EmittedSymbol) error { f(s); return nil }
func (lineRecorder) Edge(extract.EmittedEdge) error         { return nil }

// A scan meets half-typed code. It must take what is there and not fail.
func TestBrokenCodeIsTolerated(t *testing.T) {
	for _, src := range []string{
		"struct { }", "extension { func f() {} }", "class A { var : Int }",
		"class A { func f() { a.; .b(); if let = 1 {} } }", "enum E { case (Int) }",
		"class A { let x: ; func ( }", "struct A: { var b: [", "func f(_: Int, x) { { in }() }",
	} {
		if err := run(t, src, &recorder{}); err != nil {
			t.Errorf("%q: %v", src, err)
		}
	}
}

// What the environment wrappers and modifiers name, and the shapes that
// name nothing.
func TestEnvironmentReadsAndInjections(t *testing.T) {
	got := edgesOf(t, `
struct Screen: View {
  @Environment(Theme.self) private var theme
  @Environment(Shop.Cart.self) private var cart: Shop.Cart?
  @Environment(\.printer) private var printer
  @Environment private var broken
  func run() { theme.apply() }
  var body: some View {
    Row().environment(theme).environment(\.printer, office)
    Row().environmentObject(app.session).environmentObject().environment { x in x }
  }
}
extension EnvironmentValues { @Entry var compact = Flag() }`)
	equal(t, got,
		"inherits Screen->View",
		"composes Screen->Theme(theme)",
		"composes Screen->Shop.Cart(cart)",
		"references Screen->EnvironmentValues.printer",
		"calls Screen.run->Theme.apply",
		"references Screen.body->EnvironmentValues.printer",
		"calls Screen.body->Row.environment",
		"references Screen.body->Theme",
		"calls Screen.body->Row",
		"references Screen.body->Screen.office",
		"calls Screen.body->Row.environmentObject",
		"references Screen.body->[Screen.app.session]", // the type session holds
		"calls Screen.body->Row",
		"references Screen.body->session[Screen.app]",
		"references Screen.body->Screen.app",
		"calls EnvironmentValues.compact->Flag",
	)
}
