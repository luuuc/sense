package swift

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/extract"
)

// chainRecorder keeps "kind source->target[chain](field)" lines.
type chainRecorder struct{ edges []string }

func (*chainRecorder) Symbol(extract.EmittedSymbol) error { return nil }
func (r *chainRecorder) Edge(e extract.EmittedEdge) error {
	s := fmt.Sprintf("%s %s->%s", e.Kind, e.SourceQualified, e.TargetQualified)
	if e.FieldChain != "" {
		s += "[" + e.FieldChain + "]"
	}
	if e.Field != "" {
		s += "(" + e.Field + ")"
	}
	r.edges = append(r.edges, s)
	return nil
}

func edgesOf(t *testing.T, src string) []string {
	t.Helper()
	r := &chainRecorder{}
	parse(t, src, r)
	return r.edges
}

func TestStoredPropertiesHoldTheirTypes(t *testing.T) {
	for _, tc := range []struct {
		decl string
		want []string
	}{
		{"let repo: Repo", []string{"composes Shop->Repo(repo)"}},
		{"var repo: Repo?", []string{"composes Shop->Repo(repo)"}},
		{"var repo: Repo!", []string{"composes Shop->Repo(repo)"}},
		{"weak var repo: Repo?", []string{"references Shop->Repo(repo)"}},
		{"private(set) weak var repo: (any Repo)?", []string{"references Shop->Repo(repo)"}},
		{"unowned let repo: Repo", []string{"references Shop->Repo(repo)"}},
		{"unowned(unsafe) let repo: Repo", []string{"references Shop->Repo(repo)"}},
		{"var repo: (any Repo)?", []string{"composes Shop->Repo(repo)"}},
		{"var run: ((Order) -> Void)?", nil},
		{"var repo: any Repo", []string{"composes Shop->Repo(repo)"}},
		{"var repo: Data.Repo", []string{"composes Shop->Data.Repo(repo)"}},
		{"var repo: any Repo & Closer", []string{"composes Shop->Repo", "composes Shop->Closer"}},
		{"var orders: [Order]", []string{"composes Shop->Order"}},
		{"var orders: Set<Order>", []string{"composes Shop->Order"}},
		{"var orders: [ID: Order]", []string{"composes Shop->Order"}},
		{"var pair: (a: Order, b: Item)", []string{"composes Shop->Order", "composes Shop->Item"}},
		{"var action: (Order) -> Void", nil},
		{"static let shared = Shop()", []string{"calls Shop->Shop"}},
		{"@StateObject private var model = Model()", []string{"composes Shop->Model(model)", "calls Shop->Model"}},
		{"let theme = Theme.shared", []string{"composes Shop->Theme(theme)", "references Shop->Theme"}},
		{"let model = try! Model()", []string{"composes Shop->Model(model)", "calls Shop->Model"}},
		{"var name: String { value }", []string{"references Shop.name->Shop.value"}},
	} {
		t.Run(tc.decl, func(t *testing.T) {
			equal(t, edgesOf(t, "class Shop { "+tc.decl+" }"), tc.want...)
		})
	}
	equal(t, edgesOf(t, `enum Route { case list, order(id: Order), pair(Item, Int) }`),
		"composes Route->Order", "composes Route->Item", "composes Route->Int")
}

func TestTypedReceivers(t *testing.T) {
	const head = `
class Base {}
class Shop: Base {
  let repo: Repo
  var cart: Cart? { nil }
  var items: [Item]
`
	for _, tc := range []struct{ name, body, want string }{
		{"property", `repo.go()`, "Repo.go"},
		{"self property", `self.repo.go()`, "Repo.go"},
		{"optional computed property", `cart?.go()`, "Cart.go"},
		{"unwrapped property", `cart!.go()`, "Cart.go"},
		{"own static value", `Self.current.go()`, "go[Shop.current]"},
		{"subscript", `items[0].go()`, "go"},
		{"closure without parameters", `pick { () in repo.go() }`, "Repo.go"},
		{"parameter", `param.go()`, "Param.go"},
		{"annotated local", `let x: Order = make(); x.go()`, "Order.go"},
		{"constructed local", `let x = Order(); x.go()`, "Order.go"},
		{"awaited local", `let x = try await Order(); x.go()`, "Order.go"},
		{"aliased local", `let x = repo; x.go()`, "Repo.go"},
		{"cast", `let x = y as? Order; x?.go()`, "Order.go"},
		{"inline cast", `(y as! Order).go()`, "Order.go"},
		{"singleton", `Theme.shared.go()`, "Theme.go"},
		{"construction", `Order().go()`, "Order.go"},
		{"generic construction", `Order<Int>().go()`, "Order.go"},
		{"super", `super.go()`, "Base.go"},
		{"if let", `if let cart { cart.go() }`, "Cart.go"},
		{"if let alias", `if let x = self.cart, x.ok { x.go() }`, "Cart.go"},
		{"guard let", `guard let x = cart else { return }; x.go()`, "Cart.go"},
		{"closure parameter", `each { (x: Order) in x.go() }`, "Order.go"},
		{"property of a typed value", `param.store.go()`, "go[Param.store]"},
		{"property declared elsewhere", `other.go()`, "go[Shop.other]"},
		{"binding of a property", `$repo.go()`, "Repo.go"},
		{"static value", `Theme.current.go()`, "go[Theme.current]"},
		{"nested type's value", `Theme.Kind.current.go()`, "go[Theme.Kind.current]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := edgesOf(t, head+"  func f(param: Param) { "+tc.body+" }\n}")
			want := "calls Shop.f->" + tc.want
			for _, e := range got {
				if e == want {
					return
				}
			}
			t.Errorf("want %q in %q", want, got)
		})
	}
}

// A name rebound with no witness hides the property it shadows, and only for
// as long as it is in scope. An untyped receiver falls to decision 0003.
func TestShadowedReceiverLosesItsType(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"local", `let repo = make(); repo.go()`, "calls Shop.f->go"},
		{"tuple", `let (repo, _) = make(); repo.go()`, "calls Shop.f->go"},
		{"closure parameter", `each { repo in repo.go() }`, "calls Shop.f->go"},
		{"loop variable", `for repo in list { repo.go() }`, "calls Shop.f->go"},
		{"case binding", `switch x { case .a(let repo): repo.go() }`, "calls Shop.f->go"},
		{"array element", `items.go()`, "calls Shop.f->go"},
		{"after the closure", `each { repo in repo }; repo.go()`, "calls Shop.f->Repo.go"},
		{"after the if", `if let repo = make() { repo.x }; repo.go()`, "calls Shop.f->Repo.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := edgesOf(t, "class Shop { let repo: Repo; let items: [Item]; func f() { "+tc.body+" } }")
			var goes []string
			for _, e := range got {
				if e == "calls Shop.f->go" || e == "calls Shop.f->Repo.go" || e == "calls Shop.f->go[Shop.items]" {
					goes = append(goes, e)
				}
			}
			equal(t, goes, tc.want)
		})
	}
}

// Reading a computed property runs its code, and naming a type depends on
// it. A stored property has no symbol, so reading one is no edge.
func TestReadsAreReferences(t *testing.T) {
	got := edgesOf(t, `
struct Screen: View {
  let title: String
  var model: Model
  var header: some View { Text(title) }
  var body: some View {
    header
    row(model.isLoading, action: submit, for: Order.self)
    Text(Theme.shared.name)
    pick { $0.isOpen }
  }
}`)
	equal(t, got,
		"inherits Screen->View",
		"composes Screen->String(title)",
		"composes Screen->Model(model)",
		"calls Screen.header->Text",
		"references Screen.body->Screen.header",
		"calls Screen.body->row",
		"references Screen.body->Model.isLoading",
		"references Screen.body->Screen.submit",
		"references Screen.body->Order",
		"calls Screen.body->Text",
		"references Screen.body->Theme.name",
		"references Screen.body->Theme",
		"calls Screen.body->pick",
	)
}

// A type parameter stands for the type it is bound to. An unbound one could be
// anything, and must not be read as a type of the repo with the same name.
func TestTypeParametersStandForTheirBounds(t *testing.T) {
	r := &recorder{}
	parse(t, `struct Form<ViewModel: FormModel, Row, Item>: View where Item: Order, Item == Row {
    @ObservedObject var viewModel: ViewModel
    var row: Row
    var items: [Item]
    var body: some View { viewModel.save() }
    struct Footer { let model: ViewModel }
}
struct Plain { let viewModel: ViewModel }
struct Box<Content: Order> { let content: Content }
`, r)
	want := []string{
		"composes Form->FormModel@1.0",
		"composes Form->Order@1.0",
		"calls Form.body->FormModel.save@1.0",
		"composes Form.Footer->FormModel@1.0",
		"composes Plain->ViewModel@1.0",
		"composes Box->Order@1.0",
	}
	var got []string
	for _, e := range r.edges {
		if !strings.HasPrefix(e, "inherits") {
			got = append(got, e)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// A property of a value nothing types is as unknown as the value.
func TestPropertyOfAnUnknownValueIsUnknown(t *testing.T) {
	got := edgesOf(t, `func run() { unknown.cart.archive() }
`)
	if want := []string{"calls run->archive"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
