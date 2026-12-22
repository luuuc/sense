package kotlin

import (
	"unicode"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// collectMembers reads a class's properties, emits the holder edge for each,
// and returns the property -> declared-type table the call walk types its
// receivers from. A property is a `val`/`var` constructor parameter or a
// property declared in the class body.
func (w *walker) collectMembers(class *sitter.Node, name, qualified string) (map[string]string, error) {
	members := map[string]string{}
	for _, decl := range propertyDecls(class) {
		prop, typ := w.property(decl)
		if prop == "" || typ == "" {
			continue
		}
		members[prop] = typ
		if err := w.emitHolds(decl, name, qualified, w.heldType(decl, typ)); err != nil {
			return nil, err
		}
	}
	return members, nil
}

// collections are the standard collection types a property holds its
// elements through: `@OneToMany val lines: MutableList<OrderLine>` holds
// OrderLines. The value is the index of the element's type argument (a
// map holds its values).
var collections = map[string]int{
	"Array": 0, "Collection": 0, "Iterable": 0, "List": 0, "MutableCollection": 0,
	"MutableList": 0, "MutableSet": 0, "Sequence": 0, "Set": 0,
	"Map": 1, "MutableMap": 1,
}

// heldType is what a property of declared type typ holds: the element type
// of a standard collection ("" for a builtin element), otherwise typ.
func (w *walker) heldType(decl *sitter.Node, typ string) string {
	idx, ok := collections[typ]
	if !ok {
		return typ
	}
	args := typeArguments(declaredType(decl))
	if idx >= len(args) {
		return ""
	}
	return typeName(args[idx], w.source)
}

// declaredType returns the written type node of a property or parameter,
// or nil when it has none.
func declaredType(decl *sitter.Node) *sitter.Node {
	holder := decl
	if v := childOfKind(decl, "variable_declaration"); v != nil {
		holder = v
	}
	if t := childOfKind(holder, "nullable_type"); t != nil {
		return t.NamedChild(0)
	}
	return childOfKind(holder, "user_type")
}

// supertype returns the written type of one delegation specifier: `: Base`,
// `: Base()` or `: Base by inner`, or nil for a function type.
func supertype(spec *sitter.Node) *sitter.Node {
	for _, wrapper := range []string{"constructor_invocation", "explicit_delegation"} {
		if w := childOfKind(spec, wrapper); w != nil {
			return childOfKind(w, "user_type")
		}
	}
	return childOfKind(spec, "user_type")
}

// typeArguments lists the type nodes of a user type's arguments
// (`Map<Long, Customer>` -> Long, Customer); a star projection is skipped.
// A missing type (nil) has none.
func typeArguments(userType *sitter.Node) []*sitter.Node {
	if userType == nil {
		return nil
	}
	var out []*sitter.Node
	args := childOfKind(userType, "type_arguments")
	if args == nil {
		return nil
	}
	for i := uint(0); i < args.NamedChildCount(); i++ {
		if proj := args.NamedChild(i); proj.NamedChildCount() > 0 { // `*` has none
			out = append(out, proj.NamedChild(proj.NamedChildCount()-1))
		}
	}
	return out
}

// propertyDecls lists the nodes that declare a property of class: the
// constructor parameters marked val or var, then the body's properties.
func propertyDecls(class *sitter.Node) []*sitter.Node {
	var out []*sitter.Node
	for i := uint(0); i < class.NamedChildCount(); i++ {
		child := class.NamedChild(i)
		switch child.Kind() {
		case "primary_constructor":
			for j := uint(0); j < child.NamedChildCount(); j++ {
				if p := child.NamedChild(j); p.Kind() == "class_parameter" && hasChild(p, "binding_pattern_kind") {
					out = append(out, p)
				}
			}
		case "class_body":
			for j := uint(0); j < child.NamedChildCount(); j++ {
				if p := child.NamedChild(j); p.Kind() == "property_declaration" {
					out = append(out, p)
				}
			}
		}
	}
	return out
}

// property reads the name and the type of one property: a class parameter
// or a property declaration, in a class body or a function body. The type
// is the written annotation, else the class its initializer constructs
// (`val x = X()`), else "".
func (w *walker) property(decl *sitter.Node) (string, string) {
	holder := decl
	if decl.Kind() == "property_declaration" {
		if holder = childOfKind(decl, "variable_declaration"); holder == nil {
			return "", "" // `val (a, b) = ...` destructures: no single name
		}
	}
	name, typ := "", ""
	for i := uint(0); i < holder.NamedChildCount(); i++ {
		child := holder.NamedChild(i)
		if child.Kind() == "simple_identifier" && name == "" {
			name = extract.Text(child, w.source)
		} else if t := typeName(child, w.source); t != "" {
			typ = t
		}
	}
	if typ == "" {
		typ = constructed(childOfKind(decl, "call_expression"), w.source)
	}
	return name, typ
}

// constructed names the class a call constructs: `Cache()` is a constructor
// call by Kotlin's PascalCase convention, `listOf()` is not.
func constructed(call *sitter.Node, source []byte) string {
	if call == nil {
		return ""
	}
	callee := call.NamedChild(0)
	if callee == nil || callee.Kind() != "simple_identifier" {
		return ""
	}
	name := extract.Text(callee, source)
	if name == "" || !unicode.IsUpper([]rune(name)[0]) || builtinTypes[name] {
		return ""
	}
	return name
}

// emitHolds records that a class holds a value of another type.
func (w *walker) emitHolds(decl *sitter.Node, name, qualified, typ string) error {
	return w.emitTypeEdge(decl, qualified, name, typ, model.EdgeComposes)
}

// emitTypeEdge writes an edge of kind from a class to a type written in its
// declaration, at Static confidence: the type is written or constructed,
// never inferred. No type, or the class's own, is not a relationship.
func (w *walker) emitTypeEdge(at *sitter.Node, qualified, name, typ string, kind model.EdgeKind) error {
	if typ == "" || typ == name {
		return nil
	}
	line := extract.Line(at.StartPosition())
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified: qualified,
		TargetQualified: typ,
		Kind:            kind,
		Line:            &line,
		Confidence:      extract.ConfidenceStatic,
	})
}

// builtinTypes are Kotlin's standard types that name no repo symbol. A
// property of one is not a relationship, and a call through it is a
// standard-library call.
var builtinTypes = map[string]bool{
	"Any": true, "Boolean": true, "Byte": true, "Char": true, "Double": true,
	"Float": true, "Int": true, "Long": true, "Nothing": true, "Short": true,
	"String": true, "Unit": true,
}

// typeName reduces a written type to the name the resolver binds:
// `Logger?` and `List<Name>` name their base type, a qualified type keeps its
// qualifier (`java.time.Clock`), and a builtin or a function type names
// nothing.
func typeName(n *sitter.Node, source []byte) string {
	switch n.Kind() {
	case "nullable_type":
		return typeName(n.NamedChild(0), source)
	case "user_type":
		name := ""
		for i := uint(0); i < n.NamedChildCount(); i++ {
			if c := n.NamedChild(i); c.Kind() == "type_identifier" {
				if name != "" {
					name += "."
				}
				name += extract.Text(c, source)
			}
		}
		if builtinTypes[name] {
			return ""
		}
		return name
	}
	return ""
}

func childOfKind(n *sitter.Node, kind string) *sitter.Node {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if c := n.NamedChild(i); c.Kind() == kind {
			return c
		}
	}
	return nil
}

func hasChild(n *sitter.Node, kind string) bool { return childOfKind(n, kind) != nil }

// emitSupertypeArguments writes a references edge from a class to each type
// argument of its supertypes: `interface OrderRepository :
// JpaRepository<Order, Long>` names its entity nowhere else, so a Spring
// Data repository is otherwise unreachable from the entity it serves.
func (w *walker) emitSupertypeArguments(class *sitter.Node, name, qualified string) error {
	for i := uint(0); i < class.NamedChildCount(); i++ {
		spec := class.NamedChild(i)
		if spec.Kind() != "delegation_specifier" {
			continue
		}
		for _, arg := range typeArguments(supertype(spec)) {
			if err := w.emitTypeEdge(spec, qualified, name, typeName(arg, w.source), model.EdgeReferences); err != nil {
				return err
			}
		}
	}
	return nil
}
