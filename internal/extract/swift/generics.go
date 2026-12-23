package swift

import (
	"maps"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// generics maps the type parameters in scope to the type each must be, "" for
// one that may be anything. A view written over its model's protocol,
// `struct Cart<ViewModel: CartModel>: View`, holds a CartModel, and names it
// nowhere else.
type generics map[string]string

// typeOf returns the type a written name stands for.
func (g generics) typeOf(name string) string {
	if bound, ok := g[name]; ok {
		return bound
	}
	return name
}

// enter puts the parameters a type declares in scope, and returns the func
// that takes them out again.
func (w *walker) enter(n *sitter.Node) (leave func()) {
	outer := w.generics
	leave = func() { w.generics = outer }
	params := childOfKind(n, "type_parameters")
	if params == nil {
		return leave
	}
	inner := maps.Clone(outer)
	if inner == nil {
		inner = generics{}
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		if p := params.NamedChild(i); p.Kind() == "type_parameter" {
			inner[w.name(childOfKind(p, "type_identifier"))] = w.typeName(p.ChildByFieldName("name"))
		}
	}
	w.where(n, inner)
	w.generics = inner
	return leave
}

// where reads the parameters bound after the header: `where ViewModel: CartModel`.
func (w *walker) where(n *sitter.Node, g generics) {
	clause := childOfKind(n, "type_constraints")
	if clause == nil {
		return
	}
	for i := uint(0); i < clause.NamedChildCount(); i++ {
		c := childOfKind(clause.NamedChild(i), "inheritance_constraint")
		if c == nil {
			continue
		}
		name := w.text(c.ChildByFieldName("constrained_type"))
		if bound, ok := g[name]; ok && bound == "" {
			g[name] = w.typeName(c.ChildByFieldName("name"))
		}
	}
}
