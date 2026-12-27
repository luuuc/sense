package dead_test

import (
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/dead"
)

// javaCart reaches private methods every way Java can without a plain call: a
// method reference, a lambda, a field initializer, an initializer block,
// another constructor, a nested class, an outer method and an overload.
const javaCart = `package shop;
import java.util.List;
public class Cart {
  private final int size = initial();
  { prepare(); }
  static { register(); }
  public Cart() { this(helper()); }
  private Cart(int n) { }
  private static int helper() { return 1; }
  private static void register() { }
  private int initial() { return 1; }
  private void prepare() { }
  private String label(Object o) { return ""; }
  private int price(int n) { return n; }
  private int price(String s) { return 2; }
  private void outer() { }
  private void unused(int n) { }
  private void boot() { }
  private void
      bootLater() { }
  private Object readResolve() { return this; }
  private int again(int n) { return again(n - 1); }
  public List<String> show(List<Object> l) {
    Runnable r = () -> later();
    r.run();
    return l.stream().map(this::label).toList();
  }
  private void later() { price(1); new Line().go(); }
  private class Line {
    void go() { outer(); }
    private int unusedInside() { return 1; }
  }
}
`

// Only what nothing names is dead. The test shares the class's name and says
// nothing of its methods; a constructor is as alive as its class.
func TestJavaDeadIsOnlyWhatNothingReaches(t *testing.T) {
	result := scanFiles(t, map[string]string{
		"src/main/java/shop/Cart.java":       javaCart,
		"src/main/java/shop/Main.java":       "package shop;\npublic class Main { public static void main(String[] a) { new Cart().show(null); new Basket(1); } }\n",
		"src/main/java/shop/Basket.java":     "package shop;\npublic class Basket { public Basket(int n) { } public void empty() { } }\n",
		"src/test/java/shop/CartTest.java":   "package shop;\npublic class CartTest { void shows() { post(\"/cart\"); } }\n",
		"src/test/java/shop/BasketTest.java": "package shop;\npublic class BasketTest { }\n",
	})
	var proven, maybe []string
	for _, f := range result.Findings {
		if f.Verdict == dead.VerdictDead {
			proven = append(proven, f.Symbol.Qualified)
		} else {
			maybe = append(maybe, f.Symbol.Qualified)
		}
	}
	slices.Sort(proven)
	slices.Sort(maybe)
	if want := []string{"Cart.Line.unusedInside", "Cart.unused"}; !slices.Equal(proven, want) {
		t.Errorf("dead: %q, want %q", proven, want)
	}
	// Spring's XML may name boot, the JVM calls readResolve.
	if want := []string{"Basket.empty", "Cart.boot", "Cart.bootLater", "Cart.readResolve"}; !slices.Equal(maybe, want) {
		t.Errorf("possibly dead: %q, want %q", maybe, want)
	}
}
