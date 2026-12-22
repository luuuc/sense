package dead_test

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/dead"
	"github.com/luuuc/sense/internal/scan"
)

// kotlinReachShapes reaches private functions every way Kotlin can: a plain
// call, an operator (`a + b`, `x[1]`, `x()`, destructuring), an infix call, a
// callable reference, and code outside any function (an init block, a
// secondary constructor, a property initializer and getter, a default
// argument, a lazy delegate). Only `unused` and `reallyUnused` are dead.
const kotlinReachShapes = `package app

class Money(val cents: Long) {
    private operator fun plus(o: Money): Money = Money(cents + o.cents)
    private infix fun over(o: Money): Boolean = cents > o.cents
    private fun double(x: Int): Int = x * 2
    private fun unused(): Int = 1
    private fun direct(): Int = 2
    private val lazyVal by lazy { compute() }
    private fun compute(): Int = 3
    private operator fun get(i: Int): Int = i

    fun use(other: Money): Boolean {
        val s = this + other
        val l = listOf(1, 2).map(::double)
        val g = this[1]
        return (s over other) && direct() > 0 && l.isNotEmpty() && lazyVal > 0 && g > 0 && Cart("c").show() != ""
    }
}

class Cart(private val size: Int = defaultSize()) {
    private val label = makeLabel()
    private val count: Int
        get() = countIt()

    init {
        setup()
    }

    constructor(name: String) : this(name.length) {
        fromSecondary()
    }

    private fun setup() {}
    private fun fromSecondary() {}
    private fun makeLabel(): String = "x"
    private fun countIt(): Int = 1
    private operator fun invoke(): Int = 1
    private operator fun component1(): Int = 1
    private fun reallyUnused() {}

    fun show(): String {
        val n = this()
        val (a) = this
        return "$n $a $count $label"
    }

    companion object {
        private fun defaultSize(): Int = 3
    }
}
`

// A private Kotlin function is dead only when nothing reaches it. An
// operator is reached through a symbol (`+`, `[]`, `()`, destructuring) that
// never writes its name, so it is never proven dead; every other shape
// writes the name, and the two functions nothing reaches are dead.
func TestKotlinPrivateFunctionsAreDeadOnlyWhenUnreached(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "src", "app", "Shapes.kt"), kotlinReachShapes)
	ctx := context.Background()
	if _, err := scan.Run(ctx, scan.Options{Root: root, Output: &bytes.Buffer{}, Warnings: io.Discard}); err != nil {
		t.Fatalf("scan.Run: %v", err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	result, err := dead.FindDead(ctx, db, dead.Options{})
	if err != nil {
		t.Fatalf("FindDead: %v", err)
	}
	found := verdictByQualified(result)
	for _, q := range []string{"app.Money.unused", "app.Cart.reallyUnused"} {
		if found[q] != dead.VerdictDead {
			t.Errorf("%s = %q, want dead", q, found[q])
		}
	}
	for q, v := range found {
		if v == dead.VerdictDead && q != "app.Money.unused" && q != "app.Cart.reallyUnused" {
			t.Errorf("%s is reached but reported dead", q)
		}
	}
}
