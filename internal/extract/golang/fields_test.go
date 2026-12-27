package golang

import (
	"errors"
	"slices"
	"testing"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// fieldEmitter keeps the fields and the chains of the calls. It refuses the
// field named refuse.
type fieldEmitter struct {
	fields []extract.GoField
	chains map[string]string
	roots  map[string]string
	refuse string
}

func (e *fieldEmitter) Symbol(extract.EmittedSymbol) error { return nil }
func (e *fieldEmitter) Edge(edge extract.EmittedEdge) error {
	if edge.FieldChain != "" {
		e.chains[edge.TargetQualified], e.roots[edge.TargetQualified] = edge.FieldChain, edge.TargetImportPath
	}
	return nil
}
func (e *fieldEmitter) GoField(f extract.GoField) error {
	if f.Name == e.refuse {
		return errors.New("refused")
	}
	e.fields = append(e.fields, f)
	return nil
}

func fieldsOf(t *testing.T, src, refuse string) (*fieldEmitter, error) {
	t.Helper()
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(Extractor{}.Grammar()); err != nil {
		t.Fatal(err)
	}
	tree := parser.Parse([]byte(src), nil)
	defer tree.Close()
	e := &fieldEmitter{chains: map[string]string{}, roots: map[string]string{}, refuse: refuse}
	return e, Extractor{}.Extract(tree, []byte(src), "p.go", e)
}

func TestFieldsAreStreamedWithTheirDeclaredType(t *testing.T) {
	e, err := fieldsOf(t, `package p

import "example.com/m/store"

type H[T any] struct {
	a, b  *store.Store
	c     Local
	d     Registry[int]
	*store.Base
	Mixin
	item  T
	name  string
	list  []Local
	index map[string]Local
	run   func()
	lost  missing.Type
	in    struct{ x Local }
}

type Alias = store.Store
type Defined store.Store

type Empty struct{}

type Reader interface {
	store.Saver
	Read()
}
`, "")
	if err != nil {
		t.Fatal(err)
	}
	const path = "example.com/m/store"
	want := []extract.GoField{
		{Struct: "H", Name: "a", Type: "Store", ImportPath: path},
		{Struct: "H", Name: "b", Type: "Store", ImportPath: path},
		{Struct: "H", Name: "c", Type: "Local"},
		{Struct: "H", Name: "d", Type: "Registry"},
		{Struct: "H", Name: "Base", Type: "Base", ImportPath: path, Embedded: true},
		{Struct: "H", Name: "Mixin", Type: "Mixin", Embedded: true},
		{Struct: "Alias", Name: "Store", Type: "Store", ImportPath: path, Embedded: true},
		{Struct: "Reader", Name: "Saver", Type: "Saver", ImportPath: path, Embedded: true},
	}
	if !slices.Equal(e.fields, want) {
		t.Errorf("got  %+v\nwant %+v", e.fields, want)
	}
}

func TestACallOnAFieldCarriesItsChain(t *testing.T) {
	e, err := fieldsOf(t, `package p

import "example.com/m/store"

func (h *H) Create(s *store.Store, n int) {
	h.svc.Save()
	h.app.db.Ping()
	s.log.Write()
	unknown.svc.Save()
	h.get().Save()
	h.items[0].Save()
	h.plain()
}
`, "")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"h.svc.Save": "H.svc", "h.app.db.Ping": "H.app.db", "s.log.Write": "Store.log"}
	if len(e.chains) != len(want) {
		t.Errorf("chains %v, want %v", e.chains, want)
	}
	for call, chain := range want {
		if e.chains[call] != chain {
			t.Errorf("%s: chain %q, want %q", call, e.chains[call], chain)
		}
	}
	if e.roots["s.log.Write"] != "example.com/m/store" || e.roots["h.svc.Save"] != "" {
		t.Errorf("the first type's package: %v", e.roots)
	}
}

func TestARefusedFieldStopsTheFile(t *testing.T) {
	src := "package p\n\ntype H struct{ svc Store }\n\ntype A = B\n\ntype R interface{ Saver }\n"
	for _, name := range []string{"svc", "B", "Saver"} {
		if _, err := fieldsOf(t, src, name); err == nil {
			t.Errorf("%s: the emitter's error was swallowed", name)
		}
	}
}
