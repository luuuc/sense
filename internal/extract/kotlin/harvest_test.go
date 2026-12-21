package kotlin

import (
	"errors"
	"slices"
	"testing"
)

// mentionRec records mentions and can fail on the first one.
type mentionRec struct {
	rec
	mentions []string
	fail     error
}

func (m *mentionRec) MentionName(n string) error {
	if m.fail != nil {
		return m.fail
	}
	m.mentions = append(m.mentions, n)
	return nil
}

// Every name the file writes is a mention except a declaration's own:
// a call, a callable reference, an infix call and a type use all name their
// target; the class, object and function declarations do not name
// themselves, so an unused one can still be proven unmentioned.
func TestMentionsSkipDeclarationNames(t *testing.T) {
	src := `class Cart {
    init { setup() }
    fun show(xs: List<Item>) { xs.map(::double); a over b }
    private fun unused() {}
}
object Registry
`
	em := &mentionRec{}
	if err := (Extractor{}).Extract(parse(t, src), []byte(src), "f.kt", em); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"setup", "double", "over", "Item", "List", "xs"} {
		if !slices.Contains(em.mentions, want) {
			t.Errorf("missing mention %q in %v", want, em.mentions)
		}
	}
	for _, decl := range []string{"Cart", "show", "unused", "Registry"} {
		if slices.Contains(em.mentions, decl) {
			t.Errorf("declaration name %q was harvested", decl)
		}
	}
	if !(Extractor{}).HarvestsMentions() {
		t.Error("the Kotlin walker must report its harvest")
	}
}

// A failing mention emit stops the extraction with its error; an emitter
// that takes no mentions gets none.
func TestMentionEmitErrorPropagates(t *testing.T) {
	src := "class A { fun f() { g() } }"
	boom := errors.New("boom")
	if err := (Extractor{}).Extract(parse(t, src), []byte(src), "f.kt", &mentionRec{fail: boom}); !errors.Is(err, boom) {
		t.Errorf("err = %v, want boom", err)
	}
	if err := (Extractor{}).Extract(parse(t, src), []byte(src), "f.kt", &rec{}); err != nil {
		t.Errorf("plain emitter: %v", err)
	}
	if isDefinitionName(parse(t, src).RootNode()) {
		t.Error("the root is no declaration's name")
	}
}
