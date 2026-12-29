package scan_test

import (
	"slices"
	"testing"
)

// A test that goes through HTTP names no class it tests, so its own name is the
// only link. The subject may be written in the other language, and is in the test's
// own module.
func TestJavaTestsPairWithTheirSubject(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"src/main/java/shop/Cart.java":          "package shop;\npublic class Cart { public void add() { } }\n",
		"src/main/java/shop/Till.kt":            "package shop\n\nclass Till\n",
		"src/main/java/shop/Drawer.java":        "package shop;\npublic class Drawer { }\n",
		"src/main/java/shop/Utils.java":         "package shop;\npublic class Utils { }\n",
		"src/test/java/shop/CartTest.java":      "package shop;\npublic class CartTest { void adds() { post(\"/cart\"); } }\n",
		"src/test/java/shop/TestCart.java":      "package shop;\npublic class TestCart { void adds() { post(\"/cart\"); } }\n",
		"src/test/java/shop/TillTest.java":      "package shop;\npublic class TillTest { void opens() { post(\"/till\"); } }\n",
		"src/test/kotlin/shop/DrawerTest.kt":    "package shop\n\nclass DrawerTest\n",
		"src/test/java/shop/UtilsHelper.java":   "package shop;\npublic class UtilsHelper { }\n",
		"other/src/test/java/shop/UtilsIT.java": "package shop;\npublic class UtilsIT { }\n",
	})
	mustScan(t, root)
	want := []string{
		"CartTest tests Cart.java 0.8", "CartTest tests Cart.java 0.8", // Cart, and its add
		"TestCart tests Cart.java 0.8", "TestCart tests Cart.java 0.8",
		"TillTest tests Till.kt 0.8",
		"shop.DrawerTest tests Drawer.java 0.8",
	}
	if got := linksOf(t, root, "tests"); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
