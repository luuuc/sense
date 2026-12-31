package scan_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// elixirShop is a small Phoenix app. wantElixir lists what each of its files
// reaches.
var elixirShop = map[string]string{
	"config/config.exs": "import Config\nconfig :shop, :repo, Shop.Repo.Live\nconfig :shop, :mailers, order: Shop.Mail.Smtp\n",
	"config/test.exs":   "import Config\nconfig :shop, :repo, Shop.Repo.Mock\n",

	"lib/shop/repo.ex": `
defmodule Shop.Repo do
  @callback all() :: list
end
defmodule Shop.Repo.Live do
  @behaviour Shop.Repo
  def all, do: []
end
defmodule Shop.Repo.Mock do
  @behaviour Shop.Repo
  def all, do: []
end
defmodule Shop.Mail.Smtp do
  def send(order), do: order
end
`,
	"lib/shop/priced.ex": `
defprotocol Shop.Priced do
  def price(item)
end
defimpl Shop.Priced, for: Shop.Order do
  def price(order), do: order.total
end
defmodule Shop.Line do
  defimpl Shop.Priced do
    def price(line), do: line.cost
  end
end
`,
	"lib/shop/orders.ex": `
defmodule Shop.Orders do
  alias Shop.Priced
  import Shop.Money
  @repo Application.compile_env!(:shop, :repo)
  @mailer Application.compile_env!(:shop, :mailers)[:order]

  def all, do: @repo.all()
  def total(order), do: round_up(Priced.price(order))
  def send(order), do: mailer().send(order)
  def missing, do: Shop.Nowhere.all() + all(1) + send()
  defp mailer, do: @mailer
  defp round_up(x), do: x
end
`,
	"lib/shop/money.ex": `
defmodule Shop.Money do
  def round_up(x), do: x
  def cents(x), do: x * 100
end
defmodule Other.Money do
  def cents(x), do: x
end
`,
	"lib/shop_web/controllers/order_controller.ex": `
defmodule ShopWeb.OrderController do
  alias Shop.Orders
  def index(conn, _), do: render(conn, "index.html", orders: Orders.all())
  def show(conn, _), do: render(conn, pick(conn))
  def page(conn, _), do: conn |> put_view(ShopWeb.PageHTML) |> render(:home)
  defp pick(_), do: "show.html"
end
`,
	"lib/shop_web/controllers/page_controller.ex": `
defmodule ShopWeb.PageController do
  def home(conn, _), do: render(conn, :home)
end
`,
	"lib/shop_web/controllers/page_html.ex": `
defmodule ShopWeb.PageHTML do
  use ShopWeb, :html
  import ShopWeb.Components
  embed_templates "page_html/*"
  def title(_), do: "Shop"
end
`,
	"lib/shop_web/controllers/page_html/home.html.heex": "<h1>{title(@conn)}</h1>\n<.badge kind=\"new\" />\n<Components.badge />\n<ShopWeb.Components.badge />\n<.nowhere />\n",
	"lib/shop_web/components.ex": `
defmodule ShopWeb.Components do
  use Phoenix.Component
  def badge(assigns) do
    ~H"""
    <span>{label(@kind)}<.dot /></span>
    """
  end
  def dot(assigns), do: ~H"<i />"
  defp label(kind), do: kind
end
`,
	"lib/shop_web/views/order_view.ex": `
defmodule ShopWeb.OrderView do
  alias Shop.Orders
  import Shop.Money
  def line(order), do: render("_line.html", order: order)
end
`,
	"lib/shop_web/templates/order/index.html.eex": "<%= for o <- @orders do %>\n  <%= line(o) %>\n  <%= Orders.total(o) %>\n  <%= cents(o) %>\n<% end %>\n",
	"lib/shop_web/templates/order/show.html.eex":  "<%= render \"_line.html\", order: @order %>\n<%= ShopWeb.OrderView.render(\"index.html\") %>\n",
	"lib/shop_web/templates/order/_line.html.eex": "<b><%= @order.id %></b>\n",
	// A template beside a live view is its render.
	"lib/shop_web/live/cart_live.ex":        "defmodule ShopWeb.CartLive do\n  def mount(socket), do: socket\n  def count(_), do: 1\nend\n",
	"lib/shop_web/live/cart_live.html.heex": "<p>{count(@cart)}</p>\n",
	"lib/shop_web/live/cart_page.ex":        "defmodule ShopWeb.CartPage do\n  def go(a), do: ShopWeb.CartLive.render(a)\nend\n",

	"test/shop/orders_test.exs": `
defmodule Shop.OrdersTest do
  use ExUnit.Case
  alias Shop.Orders
  test "all" do
    assert Orders.all() == []
  end
end
`,
}

var wantElixir = map[string][]string{
	"lib/shop/repo.ex": {
		"Shop.Repo.Live inherits lib/shop/repo.ex Shop.Repo 1",
		"Shop.Repo.Mock inherits lib/shop/repo.ex Shop.Repo 1",
		"Shop.Repo.all calls lib/shop/repo.ex Shop.Repo.Live.all 1",
		"Shop.Repo.all calls lib/shop/repo.ex Shop.Repo.Mock.all 1",
	},
	"lib/shop/priced.ex": {
		"Shop.Priced.Shop.Line inherits lib/shop/priced.ex Shop.Priced 1",
		"Shop.Priced.Shop.Order inherits lib/shop/priced.ex Shop.Priced 1",
		"Shop.Priced.price calls lib/shop/priced.ex Shop.Priced.Shop.Line.price 1",
		"Shop.Priced.price calls lib/shop/priced.ex Shop.Priced.Shop.Order.price 1",
	},
	// The repo is the one config.exs names, not the mock of test.exs. A bare
	// name is the module's own before it is an imported one.
	"lib/shop/orders.ex": {
		"Shop.Orders.all calls lib/shop/repo.ex Shop.Repo.Live.all 1",
		"Shop.Orders.missing calls lib/shop/orders.ex Shop.Orders.all 1",
		"Shop.Orders.missing calls lib/shop/orders.ex Shop.Orders.send 1",
		"Shop.Orders.send calls lib/shop/orders.ex Shop.Orders.mailer 1",
		"Shop.Orders.send calls lib/shop/repo.ex Shop.Mail.Smtp.send 1",
		"Shop.Orders.total calls lib/shop/orders.ex Shop.Orders.round_up 1",
		"Shop.Orders.total calls lib/shop/priced.ex Shop.Priced.price 1",
	},
	"lib/shop_web/controllers/order_controller.ex": {
		"ShopWeb.OrderController.index calls lib/shop/orders.ex Shop.Orders.all 1",
		"ShopWeb.OrderController.index calls lib/shop_web/templates/order/index.html.eex phoenix-template:lib/shop_web/templates/order/index.html 1",
		"ShopWeb.OrderController.page calls lib/shop_web/controllers/page_html/home.html.heex phoenix-template:lib/shop_web/controllers/page_html/home.html 1",
		"ShopWeb.OrderController.pick calls lib/shop_web/templates/order/show.html.eex phoenix-template:lib/shop_web/templates/order/show.html 1",
		"ShopWeb.OrderController.show calls lib/shop_web/controllers/order_controller.ex ShopWeb.OrderController.pick 1",
	},
	"lib/shop_web/controllers/page_controller.ex": {
		"ShopWeb.PageController.home calls lib/shop_web/controllers/page_html/home.html.heex phoenix-template:lib/shop_web/controllers/page_html/home.html 1",
	},
	"lib/shop_web/controllers/page_html/home.html.heex": {
		"phoenix-template:lib/shop_web/controllers/page_html/home.html calls lib/shop_web/components.ex ShopWeb.Components.badge 1",
		"phoenix-template:lib/shop_web/controllers/page_html/home.html calls lib/shop_web/controllers/page_html.ex ShopWeb.PageHTML.title 1",
	},
	"lib/shop_web/components.ex": {
		"ShopWeb.Components.badge calls lib/shop_web/components.ex ShopWeb.Components.dot 1",
		"ShopWeb.Components.badge calls lib/shop_web/components.ex ShopWeb.Components.label 1",
	},
	"lib/shop_web/views/order_view.ex": {
		"ShopWeb.OrderView.line calls lib/shop_web/templates/order/_line.html.eex phoenix-template:lib/shop_web/templates/order/_line.html 1",
	},
	// A template reads names the way its view does.
	"lib/shop_web/templates/order/index.html.eex": {
		"phoenix-template:lib/shop_web/templates/order/index.html calls lib/shop/money.ex Shop.Money.cents 1",
		"phoenix-template:lib/shop_web/templates/order/index.html calls lib/shop/orders.ex Shop.Orders.total 1",
		"phoenix-template:lib/shop_web/templates/order/index.html calls lib/shop_web/views/order_view.ex ShopWeb.OrderView.line 1",
	},
	"lib/shop_web/templates/order/show.html.eex": {
		"phoenix-template:lib/shop_web/templates/order/show.html calls lib/shop_web/templates/order/_line.html.eex phoenix-template:lib/shop_web/templates/order/_line.html 1",
		"phoenix-template:lib/shop_web/templates/order/show.html calls lib/shop_web/templates/order/index.html.eex phoenix-template:lib/shop_web/templates/order/index.html 1",
	},
	"lib/shop_web/live/cart_live.html.heex": {
		"phoenix-template:lib/shop_web/live/cart_live.html calls lib/shop_web/live/cart_live.ex ShopWeb.CartLive.count 1",
	},
	"lib/shop_web/live/cart_page.ex": {
		"ShopWeb.CartPage.go calls lib/shop_web/live/cart_live.html.heex phoenix-template:lib/shop_web/live/cart_live.html 1",
	},
	"test/shop/orders_test.exs": {
		"Shop.OrdersTest calls lib/shop/orders.ex Shop.Orders.all 1",
	},
}

func checkElixir(t *testing.T, root string, want map[string][]string) {
	t.Helper()
	for file, want := range want {
		var got []string
		for _, l := range fileLinks(t, root, file) {
			got = append(got, trimZero(l))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s reaches\n%s\nwant\n%s", file, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

func TestElixirCallsAreReadWithWhatOtherFilesSay(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, elixirShop)
	mustScan(t, root)
	checkElixir(t, root, wantElixir)

	// Each file alone, the others read from the index.
	for _, file := range []string{"lib/shop/orders.ex", "lib/shop/repo.ex", "lib/shop_web/views/order_view.ex", "lib/shop_web/templates/order/index.html.eex"} {
		writeTree(t, root, map[string]string{file: elixirShop[file] + "\n"})
		mustScan(t, root)
		checkElixir(t, root, wantElixir)
	}
}

// What a file says of its modules changes the links of files that did not
// change: each step here edits one file and another one links differently.
func TestElixirUpdateLinksUntouchedFilesAgain(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	tree := map[string]string{
		"config/config.exs":                           "import Config\nconfig :shop, :repo, Shop.Live\n",
		"lib/shop/repos.ex":                           "defmodule Shop.Live do\n  def all, do: []\nend\ndefmodule Shop.Other do\n  def all, do: []\nend\n",
		"lib/shop/orders.ex":                          "defmodule Shop.Orders do\n  def all, do: Application.get_env(:shop, :repo).all()\nend\n",
		"lib/shop_web/views/order_view.ex":            "defmodule ShopWeb.OrderView do\nend\n",
		"lib/shop_web/templates/order/show.html.eex":  "<%= Orders.all() %>\n",
		"lib/shop_web/controllers/page_controller.ex": "defmodule ShopWeb.PageController do\n  def home(conn, _), do: render(conn, :home)\nend\n",
		"lib/shop_web/controllers/page_html.ex":       "defmodule ShopWeb.PageHTML do\n  embed_templates \"page_html/*\"\nend\n",
	}
	const (
		orders     = "lib/shop/orders.ex"
		show       = "lib/shop_web/templates/order/show.html.eex"
		controller = "lib/shop_web/controllers/page_controller.ex"
		home       = "lib/shop_web/controllers/page_html/home.html.heex"
	)
	writeTree(t, root, tree)
	step := func(what, file string, want ...string) {
		t.Helper()
		mustScan(t, root)
		var got []string
		for _, l := range fileLinks(t, root, file) {
			got = append(got, trimZero(l))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %s reaches %q, want %q", what, file, got, want)
		}
	}
	remove := func(file string) {
		t.Helper()
		if err := os.Remove(filepath.Join(root, file)); err != nil {
			t.Fatal(err)
		}
	}
	step("at first", orders, "Shop.Orders.all calls lib/shop/repos.ex Shop.Live.all 1")
	step("at first", show)
	step("at first", controller)

	writeTree(t, root, map[string]string{"config/config.exs": "import Config\nconfig :shop, :repo, Shop.Other\n"})
	step("config names another module", orders, "Shop.Orders.all calls lib/shop/repos.ex Shop.Other.all 1")

	writeTree(t, root, map[string]string{"lib/shop_web/views/order_view.ex": "defmodule ShopWeb.OrderView do\n  alias Shop.Orders\nend\n"})
	step("the view gains an alias", show, "phoenix-template:lib/shop_web/templates/order/show.html calls lib/shop/orders.ex Shop.Orders.all 1")

	writeTree(t, root, map[string]string{home: "<h1>Shop</h1>\n"})
	step("a template comes", controller,
		"ShopWeb.PageController.home calls "+home+" phoenix-template:lib/shop_web/controllers/page_html/home.html 1")

	remove(home)
	step("the template goes", controller)

	remove("lib/shop_web/views/order_view.ex")
	step("the view goes", show)
}
