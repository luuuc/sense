package swift

import (
	"maps"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// caller is the code being walked: the symbol its calls belong to, the type
// around it, and the names bound so far.
type caller struct {
	src    string
	scope  scope
	locals locals
}

// notCode are the nodes that hold names but run nothing: argument labels,
// patterns, types. A type declared inside a function is not indexed.
var notCode = map[string]bool{
	"class_declaration": true, "protocol_declaration": true, "attribute": true,
	"value_argument_label": true, "navigation_suffix": true, "pattern": true,
	"parameter": true, "type_annotation": true, "capture_list": true,
	"lambda_function_type": true, "directive": true, "user_type": true,
	"modifiers": true, "switch_pattern": true,
}

// opensScope are the nodes whose bindings end with them. A guard's do not:
// it binds for the code after it.
var opensScope = map[string]bool{
	"if_statement": true, "while_statement": true, "for_statement": true,
	"switch_entry": true, "do_statement": true, "catch_block": true,
}

// walkCode walks code that belongs to a type rather than to a function.
// Top-level code has no symbol to call from and is skipped.
func (w *walker) walkCode(n *sitter.Node, s scope) error {
	if s.typ == "" {
		return nil
	}
	return w.walkBody(n, caller{src: s.typ, scope: s, locals: w.withParameters(n, nil)})
}

// walkBody emits every call and read under n as made by c. A closure or a
// local function is part of the code that holds it.
func (w *walker) walkBody(n *sitter.Node, c caller) error {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		child := n.NamedChild(i)
		if field := n.FieldNameForNamedChild(uint32(i)); field == "bound_identifier" {
			if err := w.bindCondition(child, c); err != nil {
				return err
			}
			continue
		}
		if err := w.visit(child, c); err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) visit(n *sitter.Node, c caller) error {
	kind := n.Kind()
	switch {
	case notCode[kind]:
		return nil
	case opensScope[kind]:
		c.locals = maps.Clone(c.locals)
		w.hideMatched(n, c.locals)
	}
	switch kind {
	case "lambda_literal", "function_declaration":
		c.locals = w.withParameters(n, c.locals)
	case "property_declaration":
		if err := w.walkBody(n, c); err != nil {
			return err
		}
		w.bind(n, c.scope, c.locals)
		return nil
	case "simple_identifier":
		return w.readName(n, c)
	case "navigation_expression":
		if err := w.readMember(n, c); err != nil {
			return err
		}
	case "constructor_expression": // `Store<Order>()`
		if err := w.edge(n, c.src, w.typeName(n.ChildByFieldName("constructed_type")), model.EdgeCalls, extract.ConfidenceStatic); err != nil {
			return err
		}
	case "call_expression":
		return w.walkCall(n, c)
	}
	return w.walkBody(n, c)
}

// hideMatched hides the names a loop or a case pattern binds.
func (w *walker) hideMatched(n *sitter.Node, l locals) {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if k := n.NamedChild(i).Kind(); k == "pattern" || k == "switch_pattern" {
			w.hide(n.NamedChild(i), l)
		}
	}
}

// bindCondition binds the name of an `if let x = y` or `guard let x`, whose
// value is the condition after it. The shorthand binds the property x.
func (w *walker) bindCondition(id *sitter.Node, c caller) error {
	name := w.name(id)
	eq := id.NextSibling()
	if eq == nil || eq.Kind() != "=" || eq.NextNamedSibling() == nil {
		c.locals[name] = w.typeOfName(name, c.scope, c.locals)
		return w.readName(id, c)
	}
	c.locals[name] = w.typeOf(eq.NextNamedSibling(), c.scope, c.locals)
	return nil
}

// walkCall emits one call, then what its receiver and arguments run.
func (w *walker) walkCall(n *sitter.Node, c caller) error {
	callee := n.NamedChild(0)
	if callee == nil || w.isSubscript(n) {
		return w.walkBody(n, c)
	}
	if e, ok := w.callEdge(callee, c); ok {
		e.Labels = w.callLabels(n)
		if err := w.send(n, e); err != nil {
			return err
		}
	}
	if err := w.walkInjection(n, callee, c); err != nil {
		return err
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		child := n.NamedChild(i)
		var err error
		switch {
		case i > 0 || (child.Kind() != "simple_identifier" && child.Kind() != "navigation_expression"):
			err = w.visit(child, c)
		case child.Kind() == "navigation_expression" && w.typePath(child) == "":
			err = w.walkBody(child, c) // the receiver, the member being the call's own
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// callEdge names what a call calls: `f()` and `Order()` as written,
// `Order.init()` the type, and `x.f()` the f of x's type. A receiver with no
// witness for its type follows decision 0003: the bare name at
// ConfidenceNameCollision, or no edge for a common one.
func (w *walker) callEdge(callee *sitter.Node, c caller) (extract.EmittedEdge, bool) {
	e := extract.EmittedEdge{SourceQualified: c.src, Kind: model.EdgeCalls, Confidence: extract.ConfidenceStatic}
	switch callee.Kind() {
	case "simple_identifier":
		e.TargetQualified = w.name(callee)
	case "prefix_expression": // `.dark()`, a member of a type only inference knows
		return untyped(e, w.name(callee.ChildByFieldName("target")))
	case "navigation_expression":
		if path := w.typePath(callee); path != "" { // `Shop.Order()`
			e.TargetQualified = path
			break
		}
		recv, name := callee.ChildByFieldName("target"), w.member(callee)
		if recv == nil || name == "" {
			return e, false
		}
		v := w.typeOf(recv, c.scope, c.locals)
		if v.typ == "" {
			return untyped(e, name)
		}
		memberOf(&e, v, name)
	}
	return e, e.TargetQualified != ""
}

// memberOf aims e at the member name of v. Through fields this file cannot
// type, the target is the bare name and the resolver walks the chain.
func memberOf(e *extract.EmittedEdge, v value, name string) {
	switch {
	case len(v.fields) > 0:
		e.TargetQualified, e.FieldChain = name, v.chain()
	case name == "init":
		e.TargetQualified = v.typ
	default:
		e.TargetQualified = v.typ + "." + name
	}
}

// untyped applies decision 0003 to a member of an unknown type.
func untyped(e extract.EmittedEdge, name string) (extract.EmittedEdge, bool) {
	conf, ok := extract.BareNameEdge(name, commonNames)
	e.TargetQualified, e.Confidence = name, conf
	return e, ok && name != ""
}

// readName emits the use of a bare name: a type, or a member of the type
// around the code (a computed property, a method passed as an action). A
// local or a stored property is neither. The resolver binds such an edge to
// exactly that symbol or drops it, never by name alone.
func (w *walker) readName(n *sitter.Node, c caller) error {
	name := w.name(n)
	if isPositional(name) {
		return nil
	}
	if _, local := c.locals[name]; local && n.Parent().ChildByFieldName("bound_identifier") == nil {
		return nil
	}
	if startsUpper(name) {
		if name == "Self" || name == c.scope.typ {
			return nil
		}
		return w.edge(n, c.src, name, model.EdgeReferences, extract.ConfidenceStatic)
	}
	return w.readFrom(n, c, value{typ: c.scope.typ}, name)
}

// readMember emits the read of a member of a typed value.
func (w *walker) readMember(n *sitter.Node, c caller) error {
	recv, name := n.ChildByFieldName("target"), w.member(n)
	if recv == nil || startsUpper(name) || name == "self" {
		return nil
	}
	return w.readFrom(n, c, w.typeOf(recv, c.scope, c.locals), name)
}

func (w *walker) readFrom(n *sitter.Node, c caller, v value, name string) error {
	if v.typ == "" || name == "" || (name == "shared" && len(v.fields) == 0) {
		return nil
	}
	if len(v.fields) == 0 && w.types.members[v.typ][name].stored {
		return nil
	}
	e := extract.EmittedEdge{SourceQualified: c.src, Kind: model.EdgeReferences, Confidence: extract.ConfidenceStatic}
	memberOf(&e, v, name)
	if e.TargetQualified == c.src {
		return nil
	}
	return w.send(n, e)
}

// isSubscript reports whether a call_expression is `rows[i]`, which the
// grammar parses as a call.
func (w *walker) isSubscript(call *sitter.Node) bool {
	suffix := childOfKind(call, "call_suffix")
	return suffix != nil && strings.HasPrefix(w.text(suffix), "[")
}
