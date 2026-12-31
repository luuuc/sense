package dead

import "testing"

func elixirSym(qualified, name, kind, visibility string) Symbol {
	s := lsSym(name, kind, "elixir", visibility)
	s.Qualified = qualified
	return s
}

// The voice always says why a caller may be out of sight: nothing in Elixir
// is `dead` yet.
func TestElixirVoiceNeverStaysSilent(t *testing.T) {
	template := elixirSym("phoenix-template:lib/shop_web/templates/order/show.html", "show.html", "function", "public")
	template.Language = "eex"
	for _, tc := range []struct {
		s    Symbol
		want string
	}{
		{template, ReasonElixirTemplate},
		{elixirSym("Shop.Orders.total", "total", "function", "public"), ReasonElixirPublic},
		{elixirSym("Shop.Orders", "Orders", "module", "public"), ReasonElixirPublic},
		{elixirSym("Shop.Priced", "Priced", "interface", "public"), ReasonElixirPublic},
		{elixirSym("Shop.Orders.round_up", "round_up", "function", "private"), ReasonElixirPrivate},
	} {
		assertReason(t, elixirVoice{lang: tc.s.Language}, tc.s, Facts{}, tc.want)
	}
	if got := (elixirVoice{lang: "eex"}).Lang(); got != "eex" {
		t.Errorf("Lang() = %q", got)
	}
}

func TestElixirEntryPoints(t *testing.T) {
	ruby := elixirSym("Shop.Worker.handle_call", "handle_call", "function", "public")
	ruby.Language = "ruby"
	for _, tc := range []struct {
		s    Symbol
		want bool
	}{
		{elixirSym("Shop.Worker.handle_call", "handle_call", "function", "public"), true},
		{elixirSym("Shop.Worker.init", "init", "function", "public"), true},
		{elixirSym("ShopWeb.CartLive.mount", "mount", "function", "public"), true},
		{elixirSym("ShopWeb.OrderController.show", "show", "function", "public"), true},
		{elixirSym("ShopWeb.OrderController.load", "load", "function", "private"), false},
		{elixirSym("ShopWeb.CartLive.total", "total", "function", "public"), true},
		{elixirSym("Mix.Tasks.Shop.Import.run", "run", "function", "public"), true},
		{elixirSym("Shop.Import.run", "run", "function", "public"), false},
		{elixirSym("Shop.Orders.total", "total", "function", "public"), false},
		{elixirSym("Shop.Orders.update", "update", "function", "public"), false},
		{elixirSym("Shop.Worker", "Worker", "module", "public"), false},
		{ruby, false},
	} {
		if got := isElixirEntryPoint(tc.s); got != tc.want {
			t.Errorf("isElixirEntryPoint(%s) = %v, want %v", tc.s.Qualified, got, tc.want)
		}
	}
}
