package kotlin

import (
	"maps"
	"strings"
	"unicode"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// funcScope is what types a receiver inside one function: the enclosing
// class's properties, and the function's parameters and locals, which hide a
// property of the same name. `this.x` reads the properties only.
type funcScope struct {
	members map[string]string
	locals  map[string]string
}

func (f *funcScope) lookup(name string) string {
	if typ, ok := f.locals[name]; ok {
		return typ
	}
	return f.members[name]
}

// scoped returns the locals table for n's body: a copy of base with each
// parameter n declares laid over it. A typed parameter is a witness; an
// untyped one (`{ x -> ... }`) hides a property of its name. The copy keeps a
// local declared inside a lambda or local function from leaking out of it.
func (w *walker) scoped(n *sitter.Node, base map[string]string) map[string]string {
	out := make(map[string]string, len(base))
	maps.Copy(out, base)
	params := childOfKind(n, "function_value_parameters")
	if params == nil {
		params = childOfKind(n, "lambda_parameters")
	}
	if params == nil {
		return out
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		if p.Kind() != "parameter" && p.Kind() != "variable_declaration" {
			continue // a modifier: vararg, an annotation
		}
		if name, typ := w.property(p); name != "" {
			out[name] = typ
		}
	}
	return out
}

// walkCalls streams every call under n. A local function or a lambda is part
// of the function that holds it, so its calls belong there too, but it opens
// its own scope of locals; a local class is not walked (langspec indexes
// none). A local declaration types its name for the calls after it, and one
// with no witness hides a property.
func (w *walker) walkCalls(n *sitter.Node, src string, f *funcScope) error {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		child := n.NamedChild(i)
		inner := f
		switch child.Kind() {
		case "class_declaration", "object_declaration":
			continue
		case "call_expression", "infix_expression", "callable_reference", "navigation_expression":
			target, conf := w.edgeTarget(child, f)
			if err := w.emitEdge(child, src, target, conf); err != nil {
				return err
			}
		case "lambda_literal", "function_declaration":
			inner = &funcScope{members: f.members, locals: w.scoped(child, f.locals)}
		}
		if err := w.walkCalls(child, src, inner); err != nil {
			return err
		}
		if child.Kind() == "property_declaration" {
			if name, typ := w.property(child); name != "" {
				f.locals[name] = typ
			}
		}
	}
	return nil
}

// edgeTarget names what a call (`f()`, `x.m()`), an infix call (`a over b`)
// or a callable reference (`::f`) calls.
func (w *walker) edgeTarget(n *sitter.Node, f *funcScope) (string, float64) {
	switch n.Kind() {
	case "infix_expression":
		return w.infixTarget(n, f)
	case "callable_reference":
		return w.referenceTarget(n, f)
	case "navigation_expression":
		return w.navigationReferenceTarget(n, f)
	}
	return w.callTarget(n.NamedChild(0), f)
}

// navigationReferenceTarget names what `this::m` or `a.b::m` passes on: the
// grammar parses those as a navigation with a `::` suffix, unlike `x::m`.
// A plain navigation (`a.b`, or the callee of `a.b()`) names nothing here.
func (w *walker) navigationReferenceTarget(n *sitter.Node, f *funcScope) (string, float64) {
	suffix := childOfKind(n, "navigation_suffix")
	if suffix == nil || !strings.HasPrefix(extract.Text(suffix, w.source), "::") {
		return "", 0
	}
	recv, name := n.NamedChild(0), suffixName(n, w.source)
	return w.memberTarget(recv, name, extract.Text(recv, w.source)+"."+name, f)
}

// emitEdge writes a calls edge from src to target at n's line, or nothing
// when there is no target.
func (w *walker) emitEdge(n *sitter.Node, src, target string, conf float64) error {
	if target == "" {
		return nil
	}
	line := extract.Line(n.StartPosition())
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified: src,
		TargetQualified: target,
		Kind:            model.EdgeCalls,
		Line:            &line,
		Confidence:      conf,
	})
}

// callTarget names what a call calls. `X()` and `f()` keep their written
// name (a constructor call targets the class), and `this.m()` is the bare
// `m()` it means. `x.m()` through a typed
// receiver targets `Type.m`, the bare name being what lets a same-named
// method in an unrelated class win the edge. A receiver with no type witness
// follows decision 0003: the written text at ConfidenceNameCollision, or no
// edge for a common name. Anything else keeps the written text.
func (w *walker) callTarget(callee *sitter.Node, f *funcScope) (string, float64) {
	if callee == nil {
		return "", 0
	}
	if callee.Kind() == "simple_identifier" {
		return extract.Text(callee, w.source), extract.ConfidenceStatic
	}
	if callee.Kind() != "navigation_expression" {
		return "", 0
	}
	written := strings.TrimSpace(extract.Text(callee, w.source))
	return w.memberTarget(callee.NamedChild(0), suffixName(callee, w.source), written, f)
}

// memberTarget names what `recv.name` calls, written as written: through a
// typed receiver `Type.name`, through `this` the bare name, through a
// PascalCase or super receiver the written text, and through an untyped one
// decision 0003's written text at ConfidenceNameCollision, or nothing for a
// common name.
func (w *walker) memberTarget(recv *sitter.Node, name, written string, f *funcScope) (string, float64) {
	if recv == nil || name == "" {
		return "", 0
	}
	if typ := w.receiverType(recv, f); typ != "" {
		return typ + "." + name, extract.ConfidenceStatic
	}
	if recv.Kind() == "this_expression" {
		return name, extract.ConfidenceStatic // the class's own method, as a bare call names it
	}
	if !untypedReceiver(recv, w.source) {
		return written, extract.ConfidenceStatic
	}
	return untypedTarget(name, written)
}

// untypedTarget applies decision 0003 to a member reached through a
// receiver with no type witness: the written text at ConfidenceNameCollision,
// or nothing for a common name.
func untypedTarget(name, written string) (string, float64) {
	conf, ok := extract.BareNameEdge(name, kotlinCommonNames)
	if !ok {
		return "", 0
	}
	return written, conf
}

// suffixName reads the member a navigation expression selects (`.m` or `?.m`).
func suffixName(nav *sitter.Node, source []byte) string {
	suffix := childOfKind(nav, "navigation_suffix")
	if suffix == nil {
		return ""
	}
	return extract.Text(childOfKind(suffix, "simple_identifier"), source)
}

// receiverType resolves a call's receiver to a declared type, or "" when
// there is no witness. `repo` and `this.repo` are the same property.
func (w *walker) receiverType(recv *sitter.Node, f *funcScope) string {
	switch recv.Kind() {
	case "simple_identifier":
		return f.lookup(extract.Text(recv, w.source))
	case "navigation_expression":
		if inner := recv.NamedChild(0); inner != nil && inner.Kind() == "this_expression" {
			return f.members[suffixName(recv, w.source)]
		}
	}
	return ""
}

// infixTarget names what an infix call (`a over b`) calls: the member its
// middle identifier names on its left operand. A comment between the parts
// is a named child too, so it is skipped; broken code (an ERROR part) names
// nothing.
func (w *walker) infixTarget(n *sitter.Node, f *funcScope) (string, float64) {
	var parts []*sitter.Node
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if c := n.NamedChild(i); !strings.HasSuffix(c.Kind(), "comment") {
			parts = append(parts, c)
		}
	}
	if len(parts) != 3 {
		return "", 0
	}
	recv, name := parts[0], extract.Text(parts[1], w.source)
	return w.memberTarget(recv, name, strings.TrimSpace(extract.Text(recv, w.source))+"."+name, f)
}

// referenceTarget names what a callable reference passes on to be called:
// `::f` the function f, `Type::m` the member Type.m, and `x::m` the member m
// on x's type, as a call through x would. `::class` names no function.
func (w *walker) referenceTarget(n *sitter.Node, f *funcScope) (string, float64) {
	id := childOfKind(n, "simple_identifier")
	if id == nil {
		return "", 0
	}
	name := extract.Text(id, w.source)
	recv := n.NamedChild(0)
	if recv.Equals(*id) {
		return name, extract.ConfidenceStatic
	}
	written := extract.Text(recv, w.source) + "." + name
	// The grammar parses a receiver as a type, `svc::run`'s too (`this::m`
	// and `a.b::m` are navigations): case tells a type (`Money::plus`) from a
	// value, typed like a call's receiver. A type_identifier always has text,
	// so its first rune exists.
	head := extract.Text(recv, w.source)
	if unicode.IsUpper([]rune(head)[0]) {
		return written, extract.ConfidenceStatic
	}
	if typ := f.lookup(head); typ != "" {
		return typ + "." + name, extract.ConfidenceStatic
	}
	return untypedTarget(name, written)
}
