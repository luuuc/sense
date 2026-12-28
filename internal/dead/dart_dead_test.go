package dead_test

import (
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/dead"
)

// Dart code is dead only when it is private to its file, no code names it, and
// nothing can run it without naming it.
func TestDartIsDeadOnlyWhenUnreached(t *testing.T) {
	result := scanFiles(t, map[string]string{
		"lib/cart.dart": `
class Cart extends Store {
  void open() { _named(); final f = _handedOn; }
  void _named() {}
  void _handedOn() {}
  void _unused() {}
  @override
  void _overridden() {}
  void maybePublicApi() {}
}
class _UnusedClass {}
void _freeUnused() {}
void main() {}
`,
		// What a tool writes in cart_store.g.dart may call these.
		"lib/cart_store.dart": "part 'cart_store.g.dart';\nclass Store { void _calledByTheOtherPart() {} }\n",
	})
	var got []string
	for q, v := range verdictByQualified(result) {
		if v == dead.VerdictDead {
			got = append(got, q)
		}
	}
	slices.Sort(got)
	if want := []string{"Cart._unused", "_freeUnused"}; !slices.Equal(got, want) {
		t.Errorf("dead:\n got  %q\n want %q", got, want)
	}
}
