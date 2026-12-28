package dart

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// recorder keeps edges as "kind source->target[chain]" lines, "?" marking a
// guess, and fails on emission failAt.
type recorder struct {
	symbols, edges, mentions, unnamed []string
	file                              extract.DartFile
	failAt, seen                      int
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
	r.symbols = append(r.symbols, fmt.Sprintf("%s %s", s.Kind, s.Qualified))
	return r.tick()
}

func (r *recorder) Edge(e extract.EmittedEdge) error {
	s := fmt.Sprintf("%s %s->%s", e.Kind, e.SourceQualified, e.TargetQualified)
	if e.FieldChain != "" {
		s += "[" + e.FieldChain + "]"
	}
	if e.Confidence < extract.ConfidenceStatic {
		s += "?"
	}
	r.edges = append(r.edges, s)
	return r.tick()
}

func (r *recorder) DartFile(f extract.DartFile) error {
	r.file = f
	return r.tick()
}

func (r *recorder) MentionName(name string) error {
	r.mentions = append(r.mentions, name)
	return r.tick()
}

func (r *recorder) LangspecAnnotatedName(name string) error {
	r.unnamed = append(r.unnamed, name)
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
	return Extractor{}.Extract(tree, []byte(src), "a.dart", emit)
}

func parse(t *testing.T, src string) *recorder {
	t.Helper()
	r := &recorder{}
	if err := run(t, src, r); err != nil {
		t.Fatal(err)
	}
	return r
}

func equal(t *testing.T, got []string, want ...string) {
	t.Helper()
	got = slices.Clone(got)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
}

// Each body is that of a method `go` in a class.
func TestACallGoesOutWithTheWayToItsReceiver(t *testing.T) {
	for _, tc := range []struct {
		body string
		want []string
	}{
		{"pay();", []string{"calls go->pay"}},
		{"this.pay();", []string{"calls go->pay[this]"}},
		{"super.pay();", []string{"calls go->pay[super]"}},
		{"cart?.pay();", []string{"calls go->pay[cart]", "references go->cart"}},
		{"cart!.pay();", []string{"calls go->pay[cart]", "references go->cart"}},
		{"(cart ?? other).pay();", []string{"calls go->pay[cart]", "references go->cart", "references go->other"}},
		{"cart.line.pay();", []string{"calls go->pay[cart/line]", "references go->cart", "references go->line[cart]"}},
		{"cart.lines[0].pay();", []string{"calls go->pay[cart/lines/[]]", "references go->cart", "references go->lines[cart]"}},
		{"(await find()).pay();", []string{"calls go->find", "calls go->pay[find/await]"}},
		{"(x as Cart).pay();", []string{"calls go->pay[:Cart]", "references go->x"}},
		{"new Cart.of(1).pay();", []string{"calls go->of[:Cart]", "calls go->pay[:Cart]"}},
		{"const Cart();", []string{"calls go->Cart"}},
		{"o.Cart().pay();", []string{"calls go->o.Cart", "calls go->pay[o.Cart]"}},
		{"getIt.get<Cart>().pay();", []string{"calls go->get[getIt]", "calls go->pay[getIt/get<Cart>]", "references go->getIt"}},
		{"await for (final c in carts) c.pay();", []string{"calls go->pay[carts/[]]", "references go->carts"}},
		{"(1 + 2).get<Cart>().pay();", []string{"calls go->pay[:Cart]"}},
		{"make()<Cart>().pay();", []string{"calls go->make", "calls go->pay[make]"}},
		{"cart..pay()..total = tax();", []string{
			"calls go->pay[cart]", "calls go->tax", "references go->cart", "references go->total[cart]"}},
		{"Cart c = make(); c.pay();", []string{"calls go->make", "calls go->pay[:Cart]"}},
		{"var c = make(); c.pay();", []string{"calls go->make", "calls go->pay[make]"}},
		{"late Cart c; c.pay();", []string{"calls go->pay[:Cart]"}},
		{"for (final c in carts) { c.pay(); }", []string{"calls go->pay[carts/[]]", "references go->carts"}},
		{"for (Cart c in carts) { c.pay(); }", []string{"calls go->pay[:Cart]", "references go->carts"}},
		{"for (var i = 0; i < size(); i++) { pay(); }", []string{"calls go->pay", "calls go->size"}},
		{"carts.forEach((c) => c.pay());", []string{
			"calls go->forEach[carts]", "calls go->pay[carts/[]]", "references go->carts"}},
		{"find().then((Cart c) { c.pay(); });", []string{
			"calls go->find", "calls go->pay[:Cart]", "calls go->then[find]"}},
		{"void pay() {} pay();", nil},
		{"try { pay(); } on Oops catch (e, s) { e.log(); s.show(); }", []string{
			"calls go->log[:Oops]", "calls go->pay", "calls go->show?"}},
		{"try { pay(); } catch (e) { e.show(); }", []string{"calls go->pay", "calls go->show?"}},
		{"x!.y.save();", []string{"calls go->save[x/y]", "references go->x", "references go->y[x]"}},
		{"(1 + 2).save();", nil},
		{"(1 + 2).ship();", []string{"calls go->ship?"}},
		{"(-tax()).ship();", []string{"calls go->ship?", "calls go->tax"}},
		{"(1 + 2).weight;", nil},
		{"if (x case Cart c) c.pay();", []string{"calls go->pay[:Cart]", "references go->x"}},
		{"final (a, b) = pair(); a.ship();", []string{"calls go->pair", "calls go->ship?"}},
		{"switch (s) { case Status.paid: pay(); }", []string{"calls go->pay", "references go->Status", "references go->s"}},
		{"onTap(pay);", []string{"calls go->onTap", "references go->pay"}},
		{"show('${cart.total}');", []string{"calls go->show", "references go->cart", "references go->total[cart]"}},
	} {
		t.Run(tc.body, func(t *testing.T) {
			got := parse(t, "import 'o.dart' as o;\nvoid go() { "+tc.body+" }").edges
			equal(t, got, tc.want...)
		})
	}
}

func TestAMemberIsRecordedWithItsType(t *testing.T) {
	r := parse(t, `
import 'o.dart' as o;
class Cart<T extends Order, U> extends Base<T> with A, B<U> implements C {
  final Pay pay;
  final o.Rate? rate;
  final made = Pay();
  final Order Function(int) open;
  final (int, int) pair;
  final Cart? parent;
  static const limit = 3, floor = 1;
  Cart(this.pay);
  Cart.of(int id) : pay = Pay(), super.of(id);
  Cart.empty() : this(Pay());
  factory Cart.one({Rate rate = const Rate.zero()}) = _Cart.one;
  factory Cart.two() = o._Cart<int>;
  factory Cart.three() = _Cart;
  T first() => pay.next();
  static Map<String, List<Cart<int, int>>> all() => {};
  set total(int v) { v.isEven; }
  int get total => 1;
  Cart operator +(Cart other) => join(other);
}
class _CartState extends State<Cart> {}
class Both = Base with A;
extension type Id(int value) {}
extension on Cart { Id get id => Id(1); }
extension Broken {}
enum Status { @first open(1); const Status(this.code); final int code; }
typedef void Gone();
typedef Make<T extends List<Map<int, Order>>, @last U> = Cart<T> Function();
typedef Cart Old(int id);
Cart make() => Cart(1);
`)
	types := map[string]extract.DartType{}
	for _, d := range r.file.Types {
		if d.Extension {
			d.Name = "on " + d.Name
		}
		types[d.Name] = d
	}
	cart := types["Cart"]
	equal(t, cart.Params, "T:Order", "U")
	if want := []string{"B<U>", "A", "Base<T>"}; !slices.Equal(cart.Supers, want) {
		t.Errorf("Cart is made from %q, want %q", cart.Supers, want)
	}
	equal(t, cart.Interfaces, "C")
	for member, want := range map[string]string{
		"pay": ":Pay", "rate": ":Rate", "made": "Pay", "open": ":Function<Order>", "pair": "", "of": ":Cart",
		"first": ":T", "total": ":int", "limit": "",
	} {
		if got, ok := cart.Members[member]; !ok || got != want {
			t.Errorf("Cart.%s is %q (%v), want %q", member, got, ok, want)
		}
	}
	for name, want := range map[string]string{"Make": "Function<Cart<T>>", "Old": "Function<Cart>"} {
		if types[name].Alias != want {
			t.Errorf("%s stands for %q, want %q", name, types[name].Alias, want)
		}
	}
	if got := types["_CartState"].Members["widget"]; got != ":Cart" {
		t.Errorf("widget is %q, want :Cart", got)
	}
	if got := types["on Cart"].Members["id"] + types["Id"].Members["value"] + r.file.Vars["make"]; got != ":Id:int:Cart" {
		t.Errorf("the extension's id, Id's value and make are %q", got)
	}
	equal(t, types["Both"].Supers, "A", "Base")
	equal(t, r.symbols, "class Cart", "function Cart.of", "function Cart.empty", "function Cart.one", "function Cart.two",
		"function Cart.three", "method Cart.first", "function Cart.all", "method Cart.total", "class _CartState", "class Both", "class Id",
		"method Cart.id", "type Status", "type Gone", "type Make", "type Old", "function make")
	for _, want := range []string{
		"calls Cart.of->of[super]", "calls Cart.of->Pay", "calls Cart.empty->Cart", "calls Cart.empty->Pay",
		"calls Cart.one->one[:_Cart]", "calls Cart.one->zero[:Rate]", "calls Cart.two->o._Cart", "calls Cart.three->_Cart", "calls Cart->join",
		"composes Cart->Pay", "composes Cart->Rate", "calls Cart.id->Id",
	} {
		if !slices.Contains(r.edges, want) {
			t.Errorf("no %q in\n%q", want, r.edges)
		}
	}
	if slices.Contains(r.edges, "references Status->open") {
		t.Error("a constant of an enum is declared there, not used")
	}
}

func TestATypeSplitsInNameAndArguments(t *testing.T) {
	name, args := SplitType("Map<String,List<Pair<A,B>>>")
	if name != "Map" {
		t.Errorf("name %q", name)
	}
	equal(t, args, "String", "List<Pair<A,B>>")
	if name, args = SplitType("Cart"); name != "Cart" || args != nil {
		t.Errorf("Cart splits into %q and %q", name, args)
	}
}

func TestAFileSaysWhatItSees(t *testing.T) {
	r := parse(t, `
library shop;
import 'dart:io';
import 'order.dart' as o show Order;
export 'pay.dart' show Pay;
part 'cart.g.dart';
final cart = Cart(), Cart other = make();
final int size = 1;
`)
	equal(t, r.file.Imports, "dart:io", "order.dart as o")
	equal(t, r.file.Exports, "pay.dart")
	equal(t, r.file.Parts, "cart.g.dart")
	if uri, prefix := SplitImport(r.file.Imports[1]); uri != "order.dart" || prefix != "o" {
		t.Errorf("split the import into %q and %q", uri, prefix)
	}
	if r.file.Vars["cart"] != "Cart" || r.file.Vars["size"] != ":int" {
		t.Errorf("variables: %q", r.file.Vars)
	}
	if of := parse(t, "part of 'shop.dart';").file.PartOf; of != "shop.dart" {
		t.Errorf("part of %q", of)
	}
	if of := parse(t, "part of shop.cart;").file.PartOf; of != "" {
		t.Errorf("a library's name is no file, got %q", of)
	}
}

func TestNamesThatRunUnwrittenAreStreamed(t *testing.T) {
	const cart = `
class Cart {
  @override
  // why
  @protected
  int get total => _sum();
  int _sum() => 1;
}
@pragma('vm:entry-point')
void wake() {}
@riverpod
class Rates {}
@loud
mixin Quiet {}
class Pay { @late final int due = 1; }
`
	equal(t, parse(t, cart).unnamed, "Quiet", "Rates", "total", "total", "wake")
	equal(t, parse(t, "part 'cart.g.dart';"+cart).unnamed, "Quiet", "Rates", "_sum", "total", "total", "wake")
	equal(t, parse(t, "part 'more.dart';"+cart).unnamed, "Quiet", "Rates", "total", "total", "wake")
	equal(t, parse(t, "@last").unnamed)
}

func TestADeclarationIsNoMentionOfItsName(t *testing.T) {
	got := parse(t, `
class Cart extends Base { Cart(); Cart.of(); factory Cart.one() => used(); Order get order => 1; set size(int s) {} }
mixin Loud on Base {}
typedef Make = Order;
void unused() {}
`).mentions
	for _, name := range []string{"unused", "Loud", "Make", "of", "one", "order", "size"} {
		if slices.Contains(got, name) {
			t.Errorf("%s is only declared, and counts as mentioned", name)
		}
	}
	for _, name := range []string{"Base", "Order", "used", "int"} {
		if !slices.Contains(got, name) {
			t.Errorf("%s is used, and no mention", name)
		}
	}
	if broken := parse(t, "class Cart { void pay( { helper()").mentions; !slices.Contains(broken, "pay") {
		t.Errorf("a file that does not parse mentions every word, got %q", broken)
	}
	if !(Extractor{}).HarvestsMentions() || (Extractor{}).Tier() != extract.TierStandard {
		t.Error("Dart streams its mentions, at the standard tier")
	}
}

const every = `
import 'o.dart' as o;
part 'a.g.dart';
typedef Make = Order;
final cart = Cart(1);
class Cart extends Base with A {
  Cart({Rate r = const Rate.zero()}) : super(tax()) { pay(); }
  Cart.of() : this(tax());
  factory Cart.one() = _Cart.one;
  final Pay p = Pay();
  @override
  void go(Cart x) async {
    for (final a in b.c) { a.d(); }
    for (;;) { e(); }
    final (i, j) = pair();
    var k = f(g())..h(l())..m = n();
    new Cart.of(o.q[r()]);
    (await s()).t(-u(), (v) => v.w());
    switch (x) { case Status.paid: y(); }
    if (x case Cart z) z.go(x as Cart);
    (aa()).bb;
  }
}
enum Status { paid(cc()) }
extension on Cart { void dd() => ee(); }
mixin A on Base { void ff() {} }
class _NoteState extends InfoState<Note> {}
`

// Whatever fails to be stored stops the file, wherever it is written.
func TestAFailedWriteStopsTheFile(t *testing.T) {
	all := &recorder{}
	if err := run(t, every, all); err != nil || all.seen < 60 {
		t.Fatalf("%d emissions, %v", all.seen, err)
	}
	for i := 1; i <= all.seen; i++ {
		if err := run(t, every, &recorder{failAt: i}); !errors.Is(err, errEmit) {
			t.Errorf("emission %d failed and the file went on: %v", i, err)
		}
	}
}

func TestBrokenCodeIsReadAsFarAsItGoes(t *testing.T) {
	if err := (Extractor{}).Extract(nil, nil, "a.dart", &recorder{}); err != nil {
		t.Error(err)
	}
	for _, src := range []string{
		"", "class", "class {", "class A extends {", "mixin", "extension on {}", "typedef", "typedef X", "enum", "final = 1;",
		"import;", "part;", "void go( {", "class A { A() : this( }", "class A { factory A() = ; }", "class A { factory A() = }",
		"void go() { for (", "void go() { a..", "void go() { new ; const }", "void go() { switch (a) { case", "class A { final ; int }",
		"void go() { try { } on catch }", "void go() { var ; late }", "x() { (", "@", "class A { A() : super. }",
	} {
		if err := run(t, src, &recorder{}); err != nil {
			t.Errorf("%q: %v", src, err)
		}
	}
	for cut := range len(every) {
		if err := run(t, every[:cut], &recorder{}); err != nil {
			t.Fatalf("cut at %d: %v", cut, err)
		}
	}
}

func TestAWidgetCallsWhatFlutterRunsForIt(t *testing.T) {
	r := &recorder{}
	src := `
class Cart extends StatefulWidget {
  @override
  State<Cart> createState() => _CartState();
}

class _CartState extends State<Cart> {
  @override
  void initState() {}
  @protected
  @override
  Widget build(BuildContext context) => _rows();
  Widget _rows() => Text('a');
  @override
  void debug() {}
}

class CartPage extends BasePage {
  @override
  void onClose(BuildContext context) {}
}

extension Rows on Cart {
  @override
  Widget build(BuildContext context) => Text('b');
}
`
	if err := run(t, src, r); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range r.edges {
		if slices.Contains([]string{"[:Cart]", "[:_CartState]", "[:CartPage]"}, e[max(0, strings.LastIndex(e, "[")):]) {
			got = append(got, e)
		}
	}
	want := []string{
		"calls Cart->createState[:Cart]", "calls Cart->initState[:_CartState]", "calls Cart->build[:_CartState]",
		"calls CartPage->onClose[:CartPage]",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}
