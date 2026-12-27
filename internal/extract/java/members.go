package java

import (
	"slices"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// members.go streams the type of each member other files reach, for the
// resolver to walk a chain through: a field a subclass sees, and what a method
// returns. Lombok writes no getter in the source, and a record no accessor, so
// those are read off the field and the component.

// memberTypes collects a class's members in source order. One without a type is
// kept when it hides a parent's: a field of a library type, or overloads that
// return different types, as a chain does not tell those apart.
type memberTypes struct {
	names []string
	typ   map[string]string
	hides map[string]bool
}

func (m *memberTypes) add(name, typ string) {
	before, seen := m.typ[name]
	if !seen {
		m.names = append(m.names, name)
	} else if before != typ {
		typ, m.hides[name] = "", true
	}
	m.typ[name] = typ
}

func (w *walker) emitMemberTypes(fields []*sitter.Node, body *sitter.Node, c code) error {
	he, ok := w.emit.(extract.JavaHarvestEmitter)
	if cl := c.class; !ok || !cl.indexed || cl.name == "" {
		return nil
	}
	found := &memberTypes{typ: map[string]string{}, hides: map[string]bool{}}
	for _, m := range members(body) {
		if m.Kind() == "method_declaration" {
			vars := w.declareTypeParameters(m, c.vars)
			found.add(w.text(m.ChildByFieldName("name"))+"()", w.typeName(m.ChildByFieldName("type"), vars))
		}
	}
	lombok := w.annotated(body.Parent(), "Getter", "Data", "Value")
	for _, f := range fields {
		w.addField(found, f, lombok, c)
	}
	for _, name := range found.names {
		typ := found.typ[name]
		if langTypes[typ] {
			typ = ""
		}
		if typ == "" && !found.hides[name] {
			continue
		}
		m := extract.JavaMember{Class: c.class.qualified, Name: name}
		m.Type, m.Stars = w.imported(typ)
		if err := he.JavaMember(m); err != nil {
			return err
		}
	}
	return nil
}

// addField adds a field a subclass sees, and the accessor that is generated
// for a field or a record component unless the class writes its own.
func (w *walker) addField(found *memberTypes, f *sitter.Node, lombok bool, c code) {
	typ := w.typeName(declaredType(f), c.vars)
	accessor := func(name string) {
		if _, written := found.typ[name]; !written {
			found.add(name, typ)
		}
	}
	if f.Kind() != "field_declaration" {
		if f.Kind() == "formal_parameter" {
			accessor(w.text(f.ChildByFieldName("name")) + "()")
		}
		return
	}
	mods := strings.Fields(w.text(childOfKind(f, "modifiers")))
	getter := lombok && !slices.Contains(mods, "static") || w.annotated(f, "Getter")
	for _, v := range declarators(f) {
		name := w.text(v.ChildByFieldName("name"))
		if !slices.Contains(mods, "private") {
			found.add(name, typ)
			found.hides[name] = true
		}
		if getter {
			accessor("get" + strings.ToUpper(name[:1]) + name[1:] + "()")
		}
	}
}

// annotated reports whether a declaration carries one of the annotations.
func (w *walker) annotated(decl *sitter.Node, names ...string) bool {
	for _, a := range children(childOfKind(decl, "modifiers")) {
		if a.Kind() != "marker_annotation" && a.Kind() != "annotation" {
			continue
		}
		written := w.text(a.ChildByFieldName("name"))
		if slices.Contains(names, written[strings.LastIndex(written, ".")+1:]) {
			return true
		}
	}
	return false
}
