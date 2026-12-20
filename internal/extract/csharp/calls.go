package csharp

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// walkCalls streams every call in a method or constructor body. C# has no
// nested method or class declarations inside a body — a local function is a
// local_function_statement, and its calls belong to the method that holds it —
// so the whole subtree is one call scope. A lambda or local function's own
// parameters type the receivers inside it, and only there.
func (w *walker) walkCalls(n *sitter.Node, src string, members map[string]string) error {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		child := n.NamedChild(i)
		if err := w.emitCall(child, src, members); err != nil {
			return err
		}
		inner := members
		if declaresParameters(child.Kind()) {
			inner = withParameters(child, members, w.source)
		}
		if err := w.walkCalls(child, src, inner); err != nil {
			return err
		}
	}
	return nil
}

// emitCall writes the calls edge for one invocation or instantiation, and
// nothing for any other node.
func (w *walker) emitCall(n *sitter.Node, src string, members map[string]string) error {
	var target string
	conf := extract.ConfidenceStatic
	switch n.Kind() {
	case "invocation_expression":
		if err := w.emitMediatorSend(n, src); err != nil {
			return err
		}
		if err := w.emitRegistrations(n, src); err != nil {
			return err
		}
		target, conf = w.invocationTarget(n, members)
	case "object_creation_expression":
		// `new X(...)` targets the class, not its constructor, so the
		// instantiation shows up under X's called_by — the PHP lane's shape.
		target = typeName(n.ChildByFieldName("type"), w.source)
	default:
		return nil
	}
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

// invocationTarget names what an invocation calls. When the receiver is a
// field or property of the enclosing class, the target carries that member's
// declared type (`IPolicyQuery.RunAsync`) — the bare name is what lets a
// same-named method in an unrelated class win the edge. A receiver with no
// type witness follows decision 0003: the written text at
// ConfidenceNameCollision, or no edge ("") for a common name. Anything else
// keeps the written text at full confidence.
func (w *walker) invocationTarget(n *sitter.Node, members map[string]string) (string, float64) {
	fn := n.ChildByFieldName("function")
	written := strings.TrimSpace(extract.Text(fn, w.source))
	if fn == nil || fn.Kind() != "member_access_expression" {
		return written, extract.ConfidenceStatic
	}
	name := extract.Text(fn.ChildByFieldName("name"), w.source)
	recv := fn.ChildByFieldName("expression")
	if typ := w.receiverType(recv, members); typ != "" && name != "" {
		return typ + "." + name, extract.ConfidenceStatic
	}
	if !untypedReceiver(recv, w.source) {
		return written, extract.ConfidenceStatic
	}
	conf, ok := extract.BareNameEdge(name, csharpCommonNames)
	if !ok {
		return "", 0
	}
	return written, conf
}

// receiverType resolves a call's receiver to a declared type, or "" when there
// is no witness. `_policyQuery.Run()` and `this._policyQuery.Run()` are the
// same receiver, so an access rooted at `this` reads the member table too.
func (w *walker) receiverType(expr *sitter.Node, members map[string]string) string {
	if expr == nil {
		return ""
	}
	switch expr.Kind() {
	case "identifier":
		return members[extract.Text(expr, w.source)]
	case "member_access_expression":
		if inner := expr.ChildByFieldName("expression"); inner != nil && inner.Kind() == "this" {
			return members[extract.Text(expr.ChildByFieldName("name"), w.source)]
		}
	}
	return ""
}
