package swift

import (
	"maps"
	"strings"
	"unicode"
	"unicode/utf8"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// value is what an expression is known to be: a named type, then the
// properties read off it that this file does not type. `param.store`, for a
// `param: Param` declared here, is {Param, [store]}: the resolver finishes
// the walk in the file that declares Param. A zero value is unknown.
type value struct {
	typ    string
	fields []string
}

func (v value) chain() string { return strings.Join(append([]string{v.typ}, v.fields...), ".") }

// locals maps the names a function body binds to what they are. One bound to
// an unknown value still hides the property of its name.
type locals map[string]value

// typeOf reads what an expression is, from written types only.
func (w *walker) typeOf(n *sitter.Node, s scope, l locals) value {
	switch n.Kind() {
	case "self_expression":
		return value{typ: s.typ}
	case "super_expression":
		return value{typ: w.types.supers[s.typ]}
	case "simple_identifier":
		return w.typeOfName(w.name(n), s, l)
	case "navigation_expression":
		return w.typeOfMember(n, s, l)
	case "try_expression", "await_expression":
		return w.typeOfField(n, "expr", s, l)
	case "postfix_expression": // `cart!`
		return w.typeOfField(n, "target", s, l)
	case "tuple_expression": // `(x as! Order)`
		if n.NamedChildCount() == 1 {
			return w.typeOf(n.NamedChild(0), s, l)
		}
	case "as_expression":
		if t := n.ChildByFieldName("name"); t != nil {
			return value{typ: w.receiverType(t)}
		}
	case "constructor_expression":
		return value{typ: w.typeName(n.ChildByFieldName("constructed_type"))}
	case "call_expression":
		if callee := n.NamedChild(0); callee != nil && !w.isSubscript(n) {
			return value{typ: w.typePath(callee)} // a constructor call
		}
	}
	return value{}
}

func (w *walker) typeOfField(n *sitter.Node, field string, s scope, l locals) value {
	if inner := n.ChildByFieldName(field); inner != nil {
		return w.typeOf(inner, s, l)
	}
	return value{}
}

func (w *walker) typeOfName(name string, s scope, l locals) value {
	if v, ok := l[name]; ok {
		return v
	}
	switch {
	case name == "Self":
		return value{typ: s.typ}
	case startsUpper(name):
		return value{typ: name}
	case s.typ == "" || isPositional(name):
		return value{}
	}
	return w.read(value{typ: s.typ}, name)
}

func (w *walker) typeOfMember(n *sitter.Node, s scope, l locals) value {
	recv, name := n.ChildByFieldName("target"), w.member(n)
	if recv == nil || name == "" {
		return value{}
	}
	if path := w.typePath(n); path != "" {
		return value{typ: path}
	}
	return w.read(w.typeOf(recv, s, l), name)
}

// read follows one property off v. `Theme.shared` is a Theme by the
// convention every Swift singleton follows.
func (w *walker) read(v value, name string) value {
	if v.typ == "" {
		return value{}
	}
	if len(v.fields) == 0 {
		if m, ok := w.types.members[v.typ][name]; ok {
			return value{typ: m.typ}
		}
		if name == "shared" {
			return v
		}
	}
	return value{typ: v.typ, fields: append(append([]string{}, v.fields...), name)}
}

// typePath reads an expression that names a type (`Router`, `Shop.Order`) by
// Swift's convention that types alone start uppercase, or "".
func (w *walker) typePath(n *sitter.Node) string {
	switch n.Kind() {
	case "simple_identifier":
		if name := w.name(n); startsUpper(name) {
			return name
		}
	case "navigation_expression":
		outer, name := n.ChildByFieldName("target"), w.member(n)
		if outer == nil || !startsUpper(name) {
			return ""
		}
		if path := w.typePath(outer); path != "" {
			return path + "." + name
		}
	}
	return ""
}

func startsUpper(name string) bool {
	r, _ := utf8.DecodeRuneInString(name)
	return unicode.IsUpper(r)
}

// member reads the name a navigation selects: b in `a.b` and `a?.b`.
func (w *walker) member(nav *sitter.Node) string {
	suffix := nav.ChildByFieldName("suffix")
	if suffix == nil {
		return ""
	}
	return w.name(suffix.ChildByFieldName("suffix"))
}

// withParameters returns l with the parameters of a function or closure n
// laid over it. It is always a copy, so what n binds stays inside n.
func (w *walker) withParameters(n *sitter.Node, l locals) locals {
	out := maps.Clone(l)
	if out == nil {
		out = locals{}
	}
	params := n
	if typ := n.ChildByFieldName("type"); typ != nil && n.Kind() == "lambda_literal" {
		if params = typ.NamedChild(0); params == nil {
			return out
		}
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		if p.Kind() != "parameter" && p.Kind() != "lambda_parameter" {
			continue
		}
		// Both the name and the type sit in the field "name", the name first.
		v := value{}
		if t := p.NamedChild(p.NamedChildCount() - 1); t.Kind() != "simple_identifier" {
			v.typ = w.receiverType(t)
		}
		out[w.name(p.ChildByFieldName("name"))] = v
	}
	return out
}

// bind records what a local declaration names.
func (w *walker) bind(n *sitter.Node, s scope, l locals) {
	name := w.propertyName(n)
	if name == "" {
		w.hide(n.ChildByFieldName("name"), l)
		return
	}
	v := value{}
	if t := annotation(n); t != nil {
		v.typ = w.receiverType(t)
	} else if init := n.ChildByFieldName("value"); init != nil {
		v = w.typeOf(init, s, l)
	}
	l[name] = v
}

// hide binds every name in a pattern (`(a, b)`, `.order(let id)`) to an
// unknown value.
func (w *walker) hide(pattern *sitter.Node, l locals) {
	if pattern == nil {
		return
	}
	if pattern.Kind() == "simple_identifier" {
		l[w.name(pattern)] = value{}
	}
	for i := uint(0); i < pattern.NamedChildCount(); i++ {
		w.hide(pattern.NamedChild(i), l)
	}
}
