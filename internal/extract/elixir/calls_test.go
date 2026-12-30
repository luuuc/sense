package elixir

import "testing"

// Each body is that of a function `go` in the module Shop.Cart.
func bodyOf(t *testing.T, head, body string) *recorder {
	t.Helper()
	return parse(t, "defmodule Shop.Cart do\n"+head+"\n  def go(conn) do\n"+body+"\n  end\nend\n")
}

func TestACallGoesOutAsWritten(t *testing.T) {
	for _, tc := range []struct {
		body string
		want []string
	}{
		{"pay()", []string{"calls pay"}},
		{"pay", nil}, // a name alone may be a variable
		{"Shop.Bank.pay(1)", []string{"calls Shop.Bank.pay"}},
		{"Bank.pay(1)", []string{"calls Shop.Banks.Bank.pay"}},
		{"__MODULE__.pay(1)", []string{"calls Shop.Cart.pay"}},
		{"__MODULE__.Rounding.up(1)", []string{"calls Shop.Cart.Rounding.up"}},
		{"conn.Rounding.up(1)", nil},
		{"conn |> pay() |> Bank.settle()", []string{"calls pay", "calls Shop.Banks.Bank.settle"}},
		{"conn |> pay |> Bank.settle", []string{"calls pay", "calls Shop.Banks.Bank.settle"}},
		{"conn + pay", nil},
		{"plug :load_order when conn in [:show]", []string{"calls plug", "calls load_order"}},
		{"plug(Shop.Auth, :admin)", []string{"calls plug"}},
		{"plug()", []string{"calls plug"}},
		{"Enum.map(conn, &pay/1)", []string{"calls Enum.map", "calls pay"}},
		{"Enum.map(conn, &Bank.pay/1)", []string{"calls Enum.map", "calls Shop.Banks.Bank.pay"}},
		{"Enum.map(conn, &pay(&1, 2))", []string{"calls Enum.map", "calls pay"}},
		{"Enum.map(conn, & &1.id)", []string{"calls Enum.map"}},
		{"fun.(1)", nil},
		{"conn.assigns.cart", nil},
		{"conn.pay()", nil}, // a call on a value says nothing of its module
		{":erlang.now()", nil},
		{"-pay()", []string{"calls pay"}},
		{"if paid?(conn), do: Bank.settle(), else: retry()", []string{"calls if", "calls paid?", "calls Shop.Banks.Bank.settle", "calls retry"}},
		{"quote do\n  alias Shop.Other\n  Bank.pay()\nend", []string{"calls quote", "calls Shop.Banks.Bank.pay"}},
		{"def inner, do: 1", nil},
	} {
		r := bodyOf(t, "  alias Shop.Banks.Bank", tc.body)
		equal(t, r.from("Shop.Cart.go"), tc.want...)
	}
}

func TestEdgesSayTheLineOfTheCall(t *testing.T) {
	r := bodyOf(t, "", "    one()\n\n    Shop.two()")
	if r.lines["calls Shop.Cart.go->one"] != 4 || r.lines["calls Shop.Cart.go->Shop.two"] != 6 {
		t.Errorf("got %v", r.lines)
	}
}

func TestARenderNamesTheTemplateOfAView(t *testing.T) {
	for _, tc := range []struct {
		module, head, body string
		want               []string
	}{
		// A view renders its own files.
		{"ShopWeb.OrderView", "", `render("show.html", order: 1)`,
			[]string{"calls render", "calls phoenix-template:ShopWeb.OrderView/show.html"}},
		{"ShopWeb.OrderView", "", `render(ShopWeb.LineView, "_line.html", line: 1)`,
			[]string{"calls render", "calls phoenix-template:ShopWeb.LineView/_line.html"}},
		{"ShopWeb.OrderView", "  alias ShopWeb.LineView", `LineView.render("_line.html")`,
			[]string{"calls ShopWeb.LineView.render", "calls phoenix-template:ShopWeb.LineView/_line.html"}},
		{"ShopWeb.OrderView", "", `Phoenix.View.render(__MODULE__, "show.html", [])`,
			[]string{"calls Phoenix.View.render", "calls phoenix-template:ShopWeb.OrderView/show.html"}},
		{"ShopWeb.OrderView", "", `render_to_string(ShopWeb.LineView, "_line.html", [])`,
			[]string{"calls render_to_string", "calls phoenix-template:ShopWeb.LineView/_line.html"}},
		// A function may only pick the name.
		{"ShopWeb.OrderView", "", `if conn, do: "_open.html", else: "_closed.html"`,
			[]string{"calls if", "calls phoenix-template:ShopWeb.OrderView/_open.html", "calls phoenix-template:ShopWeb.OrderView/_closed.html"}},
		{"ShopWeb.OrderView", "", `"a #{conn}.html" <> "not a file" <> "dir/show.html"`, nil},
		// A controller renders with the view named after it, or the one it sets.
		{"ShopWeb.OrderController", "", `render(conn, "show.html")`,
			[]string{"calls render", "calls phoenix-template:ShopWeb.OrderView/show.html"}},
		{"ShopWeb.OrderController", "  plug :put_view, ShopWeb.PageView\n  plug :other", `render(conn, "show.html")`,
			[]string{"calls render", "calls phoenix-template:ShopWeb.PageView/show.html"}},
		{"ShopWeb.OrderController", "", `conn |> put_view(ShopWeb.PageView) |> render("show.html")`,
			[]string{"calls put_view", "calls render", "calls phoenix-template:ShopWeb.PageView/show.html"}},
		// With no template it names a function of the module that goes with it.
		{"ShopWeb.OrderController", "", `render(conn, :show, order: 1)`,
			[]string{"calls render", "calls ShopWeb.OrderHTML.show", "calls ShopWeb.OrderJSON.show"}},
		{"ShopWeb.OrderController", "", `conn |> put_view(ShopWeb.PageHTML) |> render(:home)`,
			[]string{"calls put_view", "calls render", "calls ShopWeb.PageHTML.home"}},
		{"ShopWeb.OrderController", "", `render(conn)`, []string{"calls render"}},
		{"ShopWeb.Orders", "", `render(conn, :show)`, []string{"calls render"}},
		{"ShopWeb.Orders", "", `draw(conn, :show)`, []string{"calls draw"}},
	} {
		r := parse(t, "defmodule "+tc.module+" do\n"+tc.head+"\n  def go(conn) do\n    "+tc.body+"\n  end\nend\n")
		equal(t, r.from(tc.module+".go"), tc.want...)
	}
}

// A view set in one function is not that of the next.
func TestPutViewHoldsForItsFunction(t *testing.T) {
	r := parse(t, `defmodule ShopWeb.OrderController do
  def a(conn), do: conn |> put_view(ShopWeb.PageView) |> render("a.html")
  def b(conn), do: render(conn, "b.html")
end
`)
	equal(t, r.from("ShopWeb.OrderController.a"),
		"calls put_view", "calls render", "calls phoenix-template:ShopWeb.PageView/a.html")
	equal(t, r.from("ShopWeb.OrderController.b"),
		"calls render", "calls phoenix-template:ShopWeb.OrderView/b.html")
}

func TestATemplateInsideAFunctionCallsFromIt(t *testing.T) {
	r := parse(t, `defmodule ShopWeb.Badge do
  alias ShopWeb.Icons

  def badge(assigns) do
    ~H"""
    <span class={kind(@order)}>
      <.icon name="x" />
      <Icons.small :if={@small} />
      <%= label(@order) %>
    </span>
    """
  end

  def plain, do: ~s(<.icon />)
end
`)
	equal(t, r.from("ShopWeb.Badge.badge"), "calls kind", "calls icon", "calls ShopWeb.Icons.small", "calls label")
	equal(t, r.from("ShopWeb.Badge.plain"))
	for edge, line := range map[string]int{"kind": 6, "icon": 7, "ShopWeb.Icons.small": 8, "label": 9} {
		if got := r.lines["calls ShopWeb.Badge.badge->"+edge]; got != line {
			t.Errorf("%s is on line %d, want %d", edge, got, line)
		}
	}
}
