package swift

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// member is what this file says about one property: the type a call through
// it lands on ("" when the file does not tell), and whether it is stored, so
// has no symbol of its own.
type member struct {
	typ    string
	stored bool
}

// fileTypes is what this file declares about types: their properties, the
// superclass each class names first, and the members protocols ask for.
type fileTypes struct {
	members map[string]map[string]member
	supers  map[string]string
	asked   map[string]bool
}

// collect reads every type and extension under n before the walk, because
// Swift uses a property above the line that declares it.
func (w *walker) collect(n *sitter.Node, s scope) {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		child := n.NamedChild(i)
		if isRequirement(child) {
			w.types.asked[s.qualify(w.memberName(child))] = true
		}
		switch child.Kind() {
		case "class_declaration", "protocol_declaration":
			w.collectType(child, s)
		case "property_declaration", "protocol_property_declaration":
			if name := w.propertyName(child); s.typ != "" && name != "" {
				if w.types.members[s.typ] == nil {
					w.types.members[s.typ] = map[string]member{}
				}
				w.types.members[s.typ][name] = member{typ: w.propertyType(child), stored: w.isStored(child)}
			}
		}
	}
}

func (w *walker) collectType(n *sitter.Node, s scope) {
	name, body := w.typeName(n.ChildByFieldName("name")), n.ChildByFieldName("body")
	if name == "" || body == nil {
		return
	}
	defer w.enter(n)()
	inner := scope{typ: s.qualify(name)}
	if spec := childOfKind(n, "inheritance_specifier"); spec != nil && w.text(n.ChildByFieldName("declaration_kind")) == "class" {
		w.types.supers[inner.typ] = w.typeName(spec.ChildByFieldName("inherits_from"))
	}
	w.collect(body, inner)
}

// propertyName reads the one name a property declares, or "" for a tuple
// (`let (a, b) = ...`).
func (w *walker) propertyName(n *sitter.Node) string {
	pattern := n.ChildByFieldName("name")
	if pattern == nil {
		return ""
	}
	return w.name(pattern.ChildByFieldName("bound_identifier"))
}

// memberName reads the name of a function or property.
func (w *walker) memberName(n *sitter.Node) string {
	if n.Kind() == "protocol_function_declaration" {
		return w.name(n.ChildByFieldName("name"))
	}
	return w.propertyName(n)
}

// propertyType is the type a call through a property or local lands on: the
// written one, else what its initializer constructs. Locals are typed by
// bind, which also follows an initializer into the enclosing scope.
func (w *walker) propertyType(n *sitter.Node) string {
	if t := annotation(n); t != nil {
		return w.receiverType(t)
	}
	if typ := w.environmentType(n); typ != "" {
		return typ
	}
	if value := n.ChildByFieldName("value"); value != nil {
		if v := w.typeOf(value, scope{}, nil); len(v.fields) == 0 {
			return v.typ
		}
	}
	return ""
}

// annotation returns the type node written after a property's colon, or nil.
func annotation(n *sitter.Node) *sitter.Node {
	if a := childOfKind(n, "type_annotation"); a != nil {
		return a.ChildByFieldName("name")
	}
	return nil
}

// receiverType reduces a written type to the one its members belong to:
// `Repo?`, `any Repo`, `(any Repo)?` and `some Repo` are Repo. A collection's members are
// the standard library's, and a composition has several types, so both are "".
func (w *walker) receiverType(n *sitter.Node) string {
	switch n.Kind() {
	case "optional_type", "existential_type", "opaque_type":
		if inner := n.NamedChild(0); inner != nil {
			return w.receiverType(inner)
		}
		return ""
	case "tuple_type", "tuple_type_item":
		if n.NamedChildCount() == 1 { // only parentheses, as `(any Repo)?` needs
			return w.receiverType(n.NamedChild(0))
		}
		return ""
	}
	if name := w.typeName(n); !containers[name] {
		return name
	}
	return ""
}

// containers are the generic types that hold their last argument.
var containers = map[string]bool{
	"Array": true, "ArraySlice": true, "Binding": true, "ContiguousArray": true,
	"Dictionary": true, "Optional": true, "Set": true,
}

// heldTypes lists the types a value of a written type holds: itself, or a
// collection's elements, a dictionary's values, each part of a tuple or of a
// composition. A function type holds nothing.
func (w *walker) heldTypes(n *sitter.Node) []string {
	switch n.Kind() {
	case "user_type":
		name := w.typeName(n)
		if args := childOfKind(n, "type_arguments"); containers[name] && args != nil && args.NamedChildCount() > 0 {
			return w.heldTypes(args.NamedChild(args.NamedChildCount() - 1))
		}
		return []string{name}
	case "dictionary_type":
		return w.heldTypes(n.NamedChild(n.NamedChildCount() - 1))
	case "optional_type", "existential_type", "opaque_type", "array_type",
		"protocol_composition_type", "tuple_type", "tuple_type_item":
		var out []string
		for i := uint(0); i < n.NamedChildCount(); i++ {
			out = append(out, w.heldTypes(n.NamedChild(i))...)
		}
		return out
	}
	return nil
}

// walkStored emits what a stored property holds, or only refers to when it is
// weak or unowned and so keeps nothing alive, then the calls its
// initializer and observers make, which belong to the type. The edge names
// its field only when a call through the property lands on the held type:
// the resolver walks fields from one file into another by it.
func (w *walker) walkStored(n *sitter.Node, s scope) error {
	if s.typ == "" {
		return nil
	}
	name, typ := w.propertyName(n), w.propertyType(n)
	held := []string{typ}
	if t := annotation(n); t != nil {
		held = w.heldTypes(t)
	}
	kind := model.EdgeComposes
	if childOfKind(childOfKind(n, "modifiers"), "ownership_modifier") != nil {
		kind = model.EdgeReferences
	}
	at := n
	if binding := childOfKind(n, "value_binding_pattern"); binding != nil {
		at = binding // the line with the name, below any attributes
	}
	for _, h := range held {
		field := ""
		if h == typ {
			field = name
		}
		if err := w.holds(at, s, h, field, kind); err != nil {
			return err
		}
	}
	if key := w.environmentKey(w.environmentArg(n)); key != "" {
		if err := w.edge(at, s.typ, key, model.EdgeReferences, extract.ConfidenceStatic); err != nil {
			return err
		}
	}
	return w.walkCode(n, s)
}

// walkCases emits what an enum's cases carry: `case order(Order)`.
func (w *walker) walkCases(n *sitter.Node, s scope) error {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		payload := n.NamedChild(i)
		if payload.Kind() != "enum_type_parameters" {
			continue
		}
		for j := uint(0); j < payload.NamedChildCount(); j++ {
			for _, h := range w.heldTypes(payload.NamedChild(j)) {
				if err := w.holds(payload, s, h, "", model.EdgeComposes); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// holds emits that a type holds another, or refers to it. Its own type (a singleton's
// `shared`) is no relationship.
func (w *walker) holds(at *sitter.Node, s scope, held, field string, kind model.EdgeKind) error {
	if held == s.typ {
		return nil
	}
	return w.send(at, extract.EmittedEdge{
		SourceQualified: s.typ, TargetQualified: held, Field: field,
		Kind: kind, Confidence: extract.ConfidenceStatic,
	})
}
