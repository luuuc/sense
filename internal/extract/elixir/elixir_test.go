package elixir

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// recorder keeps symbols as "kind name" lines, with what is not public or is
// only asked for, and edges as "kind source->target" lines. It fails on
// emission failAt.
type recorder struct {
	symbols, edges []string
	lines          map[string]int
	spans          map[string][2]int
	file           extract.ElixirFile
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
	line := fmt.Sprintf("%s %s", s.Kind, s.Qualified)
	if s.Visibility != "public" {
		line += " " + s.Visibility
	}
	if s.Receiver != "" {
		line += " " + s.Receiver
	}
	if s.ParentQualified != "" {
		line += " in " + s.ParentQualified
	}
	r.symbols = append(r.symbols, line)
	if r.spans == nil {
		r.spans = map[string][2]int{}
	}
	r.spans[s.Qualified] = [2]int{s.LineStart, s.LineEnd}
	return r.tick()
}

func (r *recorder) Edge(e extract.EmittedEdge) error {
	edge := fmt.Sprintf("%s %s->%s", e.Kind, e.SourceQualified, e.TargetQualified)
	r.edges = append(r.edges, edge)
	if r.lines == nil {
		r.lines = map[string]int{}
	}
	r.lines[edge] = *e.Line
	return r.tick()
}

func (r *recorder) ElixirFile(f extract.ElixirFile) error {
	r.file = f
	return r.tick()
}

// plain is an emitter that takes no file facts.
type plain struct{ *recorder }

func (p plain) ElixirFile() {}

func run(t *testing.T, file, src string, emit extract.Emitter) error {
	t.Helper()
	p := sitter.NewParser()
	defer p.Close()
	if err := p.SetLanguage(Extractor{}.Grammar()); err != nil {
		t.Fatal(err)
	}
	tree := p.Parse([]byte(src), nil)
	defer tree.Close()
	return Extractor{}.Extract(tree, []byte(src), file, emit)
}

func parseFile(t *testing.T, file, src string) *recorder {
	t.Helper()
	r := &recorder{}
	if err := run(t, file, src, r); err != nil {
		t.Fatal(err)
	}
	return r
}

func parse(t *testing.T, src string) *recorder {
	t.Helper()
	return parseFile(t, "lib/shop/a.ex", src)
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

// from returns the edges of one source, without it.
func (r *recorder) from(source string) []string {
	var out []string
	for _, e := range r.edges {
		kind, rest, _ := strings.Cut(e, " ")
		if target, ok := strings.CutPrefix(rest, source+"->"); ok {
			out = append(out, kind+" "+target)
		}
	}
	return out
}

func TestModulesProtocolsAndImplementationsAreSymbols(t *testing.T) {
	r := parse(t, `
defmodule Shop.Cart do
  defmodule Line.Item do
  end
  defimpl Shop.Priced do
  end
end
defprotocol Shop.Priced do
  def price(item)
  def price(item, currency)
end
defimpl Shop.Priced, for: [Shop.Order, Shop.Refund] do
  def price(order), do: order.total
end
defimpl Unknown do
end
defmodule do
end
defimpl do
end
defimpl Shop.Priced, for: 1 do
end
`)
	equal(t, r.symbols,
		"module Shop.Cart",
		"module Shop.Cart.Line.Item in Shop.Cart",
		"module Shop.Priced.Shop.Cart in Shop.Cart",
		"interface Shop.Priced",
		"function Shop.Priced.price requirement in Shop.Priced",
		"module Shop.Priced.Shop.Order",
		"function Shop.Priced.Shop.Order.price in Shop.Priced.Shop.Order",
		"module Shop.Priced.Shop.Refund",
		"function Shop.Priced.Shop.Refund.price in Shop.Priced.Shop.Refund",
	)
	equal(t, r.edges,
		"inherits Shop.Priced.Shop.Cart->Shop.Priced",
		"inherits Shop.Priced.Shop.Order->Shop.Priced",
		"inherits Shop.Priced.Shop.Refund->Shop.Priced",
		"calls Shop.Priced.price->elixir-impl:Shop.Priced#price",
		"calls Shop.Priced.price->elixir-impl:Shop.Priced#price",
	)
	var implements []string
	for _, m := range r.file.Modules {
		implements = append(implements, m.Name+" "+strings.Join(m.Implements, ","))
	}
	equal(t, implements, "Shop.Cart ", "Shop.Cart.Line.Item ", "Shop.Priced ",
		"Shop.Priced.Shop.Cart Shop.Priced", "Shop.Priced.Shop.Order Shop.Priced", "Shop.Priced.Shop.Refund Shop.Priced")
}

func TestAFunctionIsOneSymbolForAllItsClauses(t *testing.T) {
	r := parse(t, `defmodule Shop.Cart do
  def total(%{lines: []}), do: 0

  def total(cart) when is_map(cart) do
    sum(cart.lines)
  end

  def total(cart, tax), do: total(cart) + tax
  defp sum(lines), do: length(lines)
  defmacro each(do: block), do: block
  defmacrop quiet, do: nil
  defguard is_cart(c) when is_map(c)
  defguardp is_line(l) when is_map(l)
  def empty?, do: true
  def unquote(name)(), do: Shop.Cart.empty?()
  def a + b, do: nil
  def
end
`)
	equal(t, r.symbols,
		"module Shop.Cart",
		"function Shop.Cart.total in Shop.Cart",
		"function Shop.Cart.sum private in Shop.Cart",
		"function Shop.Cart.each in Shop.Cart",
		"function Shop.Cart.quiet private in Shop.Cart",
		"function Shop.Cart.is_cart in Shop.Cart",
		"function Shop.Cart.is_line private in Shop.Cart",
		"function Shop.Cart.empty? in Shop.Cart",
	)
	if got := r.spans["Shop.Cart.total"]; got != [2]int{2, 8} {
		t.Errorf("total spans lines %v, want 2 to 8", got)
	}
	// A definition is no call, and neither is the name it defines.
	equal(t, r.from("Shop.Cart.total"), "calls is_map", "calls sum", "calls total")
	// A function named at compile time has no symbol: its body calls from the module.
	equal(t, r.from("Shop.Cart"), "calls unquote", "calls Shop.Cart.empty?")
}

func TestCallbacksAndBehaviours(t *testing.T) {
	r := parse(t, `defmodule Shop.Repo do
  @callback all(keyword) :: [term]
  @callback get(id) :: term when id: integer
  @macrocallback wrap(term) :: Macro.t()
  @callback
  @callback broken
  def get(id), do: id
end
defmodule Shop.Memory do
  @behaviour Shop.Repo
  @behaviour
  @impl true
  def all(_), do: []
end
`)
	equal(t, r.symbols,
		"module Shop.Repo",
		"function Shop.Repo.all requirement in Shop.Repo",
		"function Shop.Repo.get in Shop.Repo",
		"function Shop.Repo.wrap requirement in Shop.Repo",
		"module Shop.Memory",
		"function Shop.Memory.all in Shop.Memory",
	)
	equal(t, r.edges,
		"calls Shop.Repo.all->elixir-impl:Shop.Repo#all",
		"calls Shop.Repo.get->elixir-impl:Shop.Repo#get",
		"calls Shop.Repo.wrap->elixir-impl:Shop.Repo#wrap",
		"inherits Shop.Memory->Shop.Repo",
	)
}

func TestDirectivesNameModulesInFull(t *testing.T) {
	r := parse(t, `defmodule Shop.Cart do
  alias Shop.{Money, Orders.Order}
  alias Shop.Mailer, as: Mail
  alias __MODULE__.Line
  alias __MODULE__
  alias Shop.{Tax, Vat}, as: Ignored
  import Money
  import Shop.Dates, only: [today: 0]
  require Logger
  use Shop.Schema, table: Order.table()
  alias :erlang
  alias()
  alias unknown.{A}

  defmodule Line do
    def cart, do: Cart.new()
  end

  defmacro __using__(_) do
    quote do
      import Shop.Helpers
      alias Shop.Quoted
    end
  end

  def go do
    alias Shop.Late
    Late.run()
    Money.zero()
    Order.new()
    Mail.send()
    Line.new()
    Cart.new()
    Tax.rate()
    Quoted.go()
  end
end
`)
	equal(t, r.from("Shop.Cart.go"),
		"calls Shop.Late.run", "calls Shop.Money.zero", "calls Shop.Orders.Order.new", "calls Shop.Mailer.send",
		"calls Shop.Cart.Line.new", "calls Shop.Cart.new", "calls Shop.Tax.rate", "calls Quoted.go")
	equal(t, r.from("Shop.Cart.Line.cart"), "calls Shop.Cart.new")
	equal(t, r.from("Shop.Cart"),
		"imports Shop.Money", "imports Shop.Dates", "calls Shop.Schema.__using__", "calls Shop.Orders.Order.table")
	cart := r.file.Modules[0]
	if cart.Name != "Shop.Cart" || !slices.Equal(cart.Imports, []string{"Shop.Money", "Shop.Dates"}) {
		t.Errorf("got %+v", cart)
	}
	for short, full := range map[string]string{
		"Money": "Shop.Money", "Order": "Shop.Orders.Order", "Mail": "Shop.Mailer", "Line": "Shop.Cart.Line",
		"Cart": "Shop.Cart", "Tax": "Shop.Tax", "Vat": "Shop.Vat", "Late": "Shop.Late",
	} {
		if cart.Aliases[short] != full {
			t.Errorf("alias %s is %q, want %q", short, cart.Aliases[short], full)
		}
	}
	if _, ok := cart.Aliases["Quoted"]; ok {
		t.Error("an alias inside quote is for the module that uses the macro")
	}
	// The module inside reads names the way the one around it does.
	line := r.file.Modules[1]
	if line.Name != "Shop.Cart.Line" || line.Aliases["Money"] != "Shop.Money" || !slices.Equal(line.Imports, cart.Imports[:2]) {
		t.Errorf("got %+v", line)
	}
}

func TestModuleLevelCodeCallsFromTheModule(t *testing.T) {
	r := parse(t, `Shop.outside()
defmodule Shop.CartTest do
  @moduletag Shop.tag()
  @doc Shop.doc()
  @spec go(Shop.t()) :: Shop.t()
  -Shop.minus()
  plug Shop.Auth, key: Shop.key()

  describe "total" do
    test "is zero" do
      assert Shop.Cart.total() == 0
    end

    def helper, do: Shop.help()
  end

  if Shop.dev?() do
    def dev, do: 1
  else
    Shop.other()
  end
end
`)
	equal(t, r.from("Shop.CartTest"),
		"calls Shop.tag", "calls Shop.minus", "calls plug", "calls Shop.key",
		"calls assert", "calls Shop.Cart.total", "calls Shop.dev?", "calls Shop.other")
	equal(t, r.symbols,
		"module Shop.CartTest",
		"function Shop.CartTest.helper in Shop.CartTest",
		"function Shop.CartTest.dev in Shop.CartTest",
	)
}

func TestDelegates(t *testing.T) {
	r := parse(t, `defmodule Shop.Cart do
  alias Shop.Store
  defdelegate all(opts), to: Store
  defdelegate first(opts), to: Store, as: :one
  defdelegate mine(opts), to: __MODULE__.Mine
  defdelegate lost(opts), to: unknown
end
`)
	equal(t, r.edges,
		"calls Shop.Cart.all->Shop.Store.all",
		"calls Shop.Cart.first->Shop.Store.one",
		"calls Shop.Cart.mine->Shop.Cart.Mine.mine",
	)
}

func TestViewsOwnTheirTemplates(t *testing.T) {
	for _, tc := range []struct{ file, module, want string }{
		{"lib/shop_web/views/order_view.ex", "ShopWeb.OrderView", "lib/shop_web/templates/order"},
		{"lib/shop_web/views/admin/order_view.ex", "ShopWeb.Admin.OrderLineView", "lib/shop_web/templates/admin/order_line"},
		{"lib/shop_web/views/cms.ex", "ShopWeb.CMS.HTMLPageView", "lib/shop_web/templates/cms/html_page"},
		{"lib/shop_web/views/v2.ex", "ShopWeb.V2OrderView", "lib/shop_web/templates/v2_order"},
		{"lib/shop_web/orders.ex", "ShopWeb.OrderView", ""},
		{"lib/shop_web/views/order.ex", "ShopWeb.Order", ""},
		{"lib/shop_web/views/view.ex", "View", ""},
	} {
		r := parseFile(t, tc.file, "defmodule "+tc.module+" do\nend\n")
		if got := strings.Join(r.file.Modules[0].Templates, ","); got != tc.want {
			t.Errorf("%s in %s owns %q, want %q", tc.module, tc.file, got, tc.want)
		}
	}
	// A component says where its templates are.
	r := parseFile(t, "lib/shop_web/components/core.ex",
		"defmodule ShopWeb.Core do\n  embed_templates \"layouts/*\"\n  embed_templates \"*.html\"\n  embed_templates name\nend\n")
	equal(t, r.file.Modules[0].Templates, "lib/shop_web/components/layouts", "lib/shop_web/components")
}

func TestEmitErrorsStopTheFile(t *testing.T) {
	src := "defmodule A do\n  def go, do: B.run()\nend\n"
	for failAt := 1; failAt <= 4; failAt++ {
		if err := run(t, "a.ex", src, &recorder{failAt: failAt}); !errors.Is(err, errEmit) {
			t.Errorf("failing emission %d: got %v", failAt, err)
		}
	}
}

func TestAFileWithNothingToSay(t *testing.T) {
	if err := (Extractor{}).Extract(nil, nil, "a.ex", &recorder{}); err != nil {
		t.Fatal(err)
	}
	r := parse(t, "IO.puts(1)\n")
	if len(r.symbols)+len(r.edges) != 0 || r.seen != 0 {
		t.Errorf("got %q %q", r.symbols, r.edges)
	}
	// An emitter that takes no file facts gets the symbols and edges.
	p := plain{&recorder{}}
	if err := run(t, "a.ex", "defmodule A do\nend\n", struct{ extract.Emitter }{p.recorder}); err != nil || len(p.symbols) != 1 {
		t.Errorf("got %v %q", err, p.symbols)
	}
}

func TestTheExtractorSaysWhatItReads(t *testing.T) {
	e := Extractor{}
	if e.Language() != "elixir" || !slices.Equal(e.Extensions(), []string{".ex", ".exs"}) || e.Tier() != extract.TierStandard {
		t.Errorf("got %s %v %s", e.Language(), e.Extensions(), e.Tier())
	}
}
