package swift

import (
	"testing"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/model"
)

// Code being typed leaves nodes without the part a reader looks for. Each one
// then answers that it knows nothing, and nothing is emitted for it.
func TestReadersOfAnIncompleteNodeKnowNothing(t *testing.T) {
	p := sitter.NewParser()
	defer p.Close()
	if err := p.SetLanguage(Extractor{}.Grammar()); err != nil {
		t.Fatal(err)
	}
	r := &recorder{}
	w := &walker{source: []byte("cart"), emit: r}
	tree := p.Parse(w.source, nil)
	defer tree.Close()
	bare := tree.RootNode().NamedChild(0) // an identifier, with no part at all

	for reader, got := range map[string]string{
		"propertyName": w.propertyName(bare),
		"member":       w.member(bare),
		"callLabels":   w.callLabels(bare),
		"receiverType": w.receiverType(nil),
		"typeOf":       w.typeOf(nil, scope{}, nil).typ,
	} {
		if got != "" {
			t.Errorf("%s = %q, want nothing", reader, got)
		}
	}
	if firstArgument(bare) != nil {
		t.Error("firstArgument found one")
	}
	if w.isDefinitionName(tree.RootNode()) {
		t.Error("a file is no definition")
	}
	bound := locals{}
	w.hide(nil, bound)
	if err := w.symbol(bare, scope{}, "", model.KindClass); err != nil {
		t.Error(err)
	}
	if len(bound)+len(r.symbols) != 0 {
		t.Errorf("bound %v, emitted %q", bound, r.symbols)
	}
}
