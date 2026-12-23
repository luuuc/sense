package dead

import "testing"

func swiftSym(qualified, name, kind, visibility string) Symbol {
	s := lsSym(name, kind, "swift", visibility)
	s.Qualified = qualified
	return s
}

// The voice raises a hand for what can run without its name being written,
// and says nothing of the rest, which the mention gate then decides.
func TestSwiftVoice(t *testing.T) {
	f := Facts{
		SwiftRuntimeNames:    map[string]struct{}{"viewDidLoad": {}},
		SwiftOpenTypes:       map[string]struct{}{"CartController": {}},
		InterfaceMethodNames: map[string]struct{}{"sync": {}},
	}
	for _, tc := range []struct {
		s    Symbol
		want string
	}{
		{swiftSym("Cart.viewDidLoad", "viewDidLoad", "method", "internal"), ReasonSwiftRuntime},
		{swiftSym("Rows.buildBlock", "buildBlock", "method", "internal"), ReasonSwiftRuntime},
		{swiftSym("Order.hash", "hash", "method", "internal"), ReasonSwiftConformance},
		{swiftSym("Order.CodingKeys", "CodingKeys", "type", "private"), ReasonSwiftConformance},
		{swiftSym("CartSync.sync", "sync", "method", "internal"), ReasonSwiftConformance},
		{swiftSym("App.CartController", "CartController", "class", "internal"), ReasonSwiftConformance},
		{swiftSym("App.CartController.tapped", "tapped", "method", "internal"), ReasonSwiftConformance},
		{swiftSym("App.CartController.State", "State", "type", "internal"), ReasonSwiftConformance},
		{swiftSym("App.CartController.tapped", "tapped", "method", "private"), ""},
		{swiftSym("Money.rounded", "rounded", "method", "public"), ReasonSwiftPublic},
		{swiftSym("sync", "sync", "function", "internal"), ""},
		{swiftSym("Money.rounded", "rounded", "method", "internal"), ""},
		{swiftSym("CartView", "CartView", "class", "internal"), ""},
	} {
		assertReason(t, swiftVoice{}, tc.s, f, tc.want)
	}
}
