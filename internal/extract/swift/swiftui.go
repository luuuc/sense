package swift

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// attribute returns the attribute called name on a declaration, or nil.
func (w *walker) attribute(n *sitter.Node, name string) *sitter.Node {
	mods := childOfKind(n, "modifiers")
	if mods == nil {
		return nil
	}
	for i := uint(0); i < mods.NamedChildCount(); i++ {
		if a := mods.NamedChild(i); a.Kind() == "attribute" && w.typeName(childOfKind(a, "user_type")) == name {
			return a
		}
	}
	return nil
}

// environmentArg returns what an `@Environment(...)` on a property names, or
// nil.
func (w *walker) environmentArg(n *sitter.Node) *sitter.Node {
	if a := w.attribute(n, model.SwiftUIEnvironment); a != nil {
		return childOfKind(a, "navigation_expression")
	}
	return nil
}

// environmentType is the T of `@Environment(T.self)`, or "". The attribute
// is the only place the property's type is written.
func (w *walker) environmentType(n *sitter.Node) string {
	arg := w.environmentArg(n)
	if arg == nil || w.member(arg) != "self" {
		return ""
	}
	return w.typePath(arg.ChildByFieldName("target"))
}

// environmentKey is the property of EnvironmentValues a `\.printer` names,
// qualified, or "".
func (w *walker) environmentKey(n *sitter.Node) string {
	if n == nil || n.Kind() != "navigation_expression" {
		return ""
	}
	root, key := n.ChildByFieldName("target"), w.member(n)
	if root == nil || root.Kind() != "key_path_expression" || root.NamedChildCount() > 0 || key == "" {
		return ""
	}
	return model.SwiftUIEnvironmentValues + "." + key
}

// walkInjection emits what `.environmentObject(session)` puts in the
// environment, as a reference to the type of its argument or to the key.
func (w *walker) walkInjection(call, callee *sitter.Node, c caller) error {
	if callee.Kind() != "navigation_expression" || !model.SwiftUIInjectors[w.member(callee)] {
		return nil
	}
	arg := firstArgument(call)
	if arg == nil {
		return nil
	}
	e := extract.EmittedEdge{SourceQualified: c.src, Kind: model.EdgeReferences, Confidence: extract.ConfidenceStatic}
	if e.TargetQualified = w.environmentKey(arg); e.TargetQualified == "" {
		v := w.typeOf(arg, c.scope, c.locals)
		if len(v.fields) > 0 {
			e.FieldChain = v.chain() // the type its last property holds
		} else {
			e.TargetQualified = v.typ
		}
	}
	return w.send(arg, e)
}

// firstArgument returns the value of a call's first parenthesized argument,
// or nil.
func firstArgument(call *sitter.Node) *sitter.Node {
	suffix := childOfKind(call, "call_suffix")
	if suffix == nil {
		return nil
	}
	args := childOfKind(suffix, "value_arguments")
	if args == nil || args.NamedChildCount() == 0 {
		return nil
	}
	return args.NamedChild(0).ChildByFieldName("value")
}
