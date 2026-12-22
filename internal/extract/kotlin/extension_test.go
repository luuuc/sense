package kotlin

import (
	"testing"

	"github.com/luuuc/sense/internal/model"
)

// An extension function belongs to the type it extends: `fun Order.total()`
// is Order.total, so its calls come from there and `o.total()` on a typed
// receiver binds to it.
func TestExtensionFunctionIsScopedToItsReceiver(t *testing.T) {
	em := mustRun(t, `
fun Order.total(): Money = Money(lines.size)

fun checkout(o: Order) { o.total() }
`)
	em.edge(t, model.EdgeCalls, "Order.total", "Money")
	em.edge(t, model.EdgeCalls, "checkout", "Order.total")
}

// The receiver is reduced like any written type. A builtin or a type
// parameter names no repo type, so that extension stays a free function;
// a member extension keeps its class (only a top-level one moves).
func TestExtensionReceiver(t *testing.T) {
	cases := map[string]string{
		"fun Order.total() = 1":            "Order",
		"fun Order?.orEmpty() = 1":         "Order",
		"fun List<Order>.sum() = 1":        "List",
		"fun shop.Order.tax() = 1":         "shop.Order",
		"fun String.slug() = 1":            "",
		"fun <T> T.also2() = 1":            "",
		"fun <T : Any> List<T>.head() = 1": "List",
		"fun plain() = 1":                  "",
	}
	for src, want := range cases {
		fn := parse(t, src).RootNode().NamedChild(0)
		if got := ExtensionReceiver(fn, []byte(src)); got != want {
			t.Errorf("%q: receiver = %q, want %q", src, got, want)
		}
	}
}

func TestMemberExtensionKeepsItsClass(t *testing.T) {
	em := mustRun(t, `
class Pricing {
    fun Order.discounted() = Money(1)
}
`)
	em.edge(t, model.EdgeCalls, "Pricing.discounted", "Money")
}
