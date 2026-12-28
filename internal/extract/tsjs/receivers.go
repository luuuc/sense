package tsjs

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// receivers.go types call receivers from what the source writes down, the way
// the C# walker does (internal/extract/csharp/members.go). A NestJS service is
// the shape it exists for:
//
//	constructor(private readonly payments: PaymentsService) {}
//	charge() { this.payments.capture() }
//
// The constructor parameter property is a field of type PaymentsService, so
// the class composes PaymentsService and the call binds to
// PaymentsService.capture instead of any same-named method in the repo.
//
// Only written types count: a field or parameter annotation, a constructor
// parameter property, or a `new X()` initialiser. No inference beyond that,
// and a receiver with no witness keeps the bare-text edge it had before.

// receiverTypes maps a receiver name to the type its declaration names.
type receiverTypes map[string]string

// collectMembers reads a class body's typed fields and constructor parameter
// properties, emits the holder edge for each, and returns the member table the
// method bodies type `this.<member>` receivers from.
func (w *walker) collectMembers(body *sitter.Node, className, classQualified string) (receiverTypes, error) {
	members := receiverTypes{}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		child := body.NamedChild(i)
		for name, typ := range w.declaredMembers(child) {
			members[name] = typ
			if err := w.emitHolds(child, className, classQualified, typ); err != nil {
				return nil, err
			}
		}
	}
	return members, nil
}

// declaredMembers returns the typed members one class-body node declares: a
// field (`logger: Logger`, `repo = new Repo()`), or the parameter properties
// of the constructor (`private readonly payments: PaymentsService`).
func (w *walker) declaredMembers(n *sitter.Node) receiverTypes {
	switch n.Kind() {
	case "public_field_definition", "field_definition":
		name := n.ChildByFieldName("name")
		if name == nil {
			name = n.ChildByFieldName("property") // the JavaScript grammar's field name
		}
		typ := w.declaredType(n.ChildByFieldName("type"), n.ChildByFieldName("value"))
		if name == nil || typ == "" {
			return nil
		}
		return receiverTypes{extract.Text(name, w.source): typ}
	case "method_definition":
		if extract.Text(n.ChildByFieldName("name"), w.source) != "constructor" {
			return nil
		}
		return w.parameterTypes(n.ChildByFieldName("parameters"), true)
	}
	return nil
}

// parameterTypes reads a parameter list's annotated identifiers. With
// propertiesOnly it keeps only constructor parameter properties - the ones
// carrying an accessibility modifier or `readonly`, which TypeScript turns
// into fields.
func (w *walker) parameterTypes(params *sitter.Node, propertiesOnly bool) receiverTypes {
	out := receiverTypes{}
	if params == nil {
		return out
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		if p.Kind() != "required_parameter" && p.Kind() != "optional_parameter" {
			continue
		}
		if propertiesOnly && !isParameterProperty(p) {
			continue
		}
		pattern := p.ChildByFieldName("pattern")
		typ := w.declaredType(p.ChildByFieldName("type"), nil)
		if pattern != nil && pattern.Kind() == "identifier" && typ != "" {
			out[extract.Text(pattern, w.source)] = typ
		}
	}
	return out
}

// isParameterProperty reports whether a constructor parameter is also a field:
// TypeScript makes it one when it carries an accessibility modifier or
// `readonly`.
func isParameterProperty(p *sitter.Node) bool {
	for i := uint(0); i < p.ChildCount(); i++ {
		switch p.Child(i).Kind() {
		case "accessibility_modifier", "readonly":
			return true
		}
	}
	return false
}

// declaredType names the type a declaration writes down: its annotation, or
// failing that a `new X()` initialiser. Primitives, unions, arrays and other
// compound types name no single class, so they return "", as does a JS
// built-in.
func (w *walker) declaredType(annotation, value *sitter.Node) string {
	if annotation != nil && annotation.NamedChildCount() > 0 {
		t := annotation.NamedChild(0)
		switch t.Kind() {
		case "type_identifier", "nested_type_identifier":
			return w.repoType(extract.Text(t, w.source))
		case "generic_type":
			return w.repoType(extract.Text(t.ChildByFieldName("name"), w.source))
		}
		return ""
	}
	if typ := w.injected(value); typ != "" {
		return typ
	}
	return w.newTarget(value)
}

// newTarget names the class a `new X()` expression instantiates, or "" (a
// JS built-in included).
func (w *walker) newTarget(n *sitter.Node) string {
	if n == nil || n.Kind() != "new_expression" {
		return ""
	}
	c := n.ChildByFieldName("constructor")
	if c == nil || c.Kind() != "identifier" {
		return ""
	}
	return w.repoType(extract.Text(c, w.source))
}

// emitHolds records that a class holds a value of another type. A class
// holding its own type is not a relationship worth an edge.
func (w *walker) emitHolds(decl *sitter.Node, className, classQualified, typ string) error {
	if typ == className {
		return nil
	}
	line := extract.Line(decl.StartPosition())
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified: classQualified,
		TargetQualified: typ,
		Kind:            model.EdgeComposes,
		Line:            &line,
		Confidence:      extract.ConfidenceStatic,
	})
}

// bodyLocals types the receivers a function body can name: its annotated
// parameters and every `const/let x: T` or `x = new X()` declarator inside it.
// The table is function-wide, not block-scoped - a name typed in one block and
// reused untyped in another is rare enough not to model.
func (w *walker) bodyLocals(body *sitter.Node) receiverTypes {
	locals := receiverTypes{}
	if fn := body.Parent(); fn != nil {
		for name, typ := range w.parameterTypes(fn.ChildByFieldName("parameters"), false) {
			locals[name] = typ
		}
	}
	// The visitor never errors, so neither does the walk.
	_ = extract.WalkNamedDescendants(body, "variable_declarator", func(d *sitter.Node) error {
		name := d.ChildByFieldName("name")
		typ := w.declaredType(d.ChildByFieldName("type"), d.ChildByFieldName("value"))
		if name != nil && name.Kind() == "identifier" && typ != "" {
			locals[extract.Text(name, w.source)] = typ
		}
		return nil
	})
	return locals
}

// typedTarget returns `Type.method` when a member call's receiver has a written
// type - a local or parameter (`repo.find()`) or a class member reached
// through `this` (`this.payments.capture()`) - and "" otherwise.
func (w *walker) typedTarget(member *sitter.Node, locals receiverTypes) string {
	prop := extract.Text(member.ChildByFieldName("property"), w.source)
	obj := member.ChildByFieldName("object")
	if prop == "" || obj == nil {
		return ""
	}
	var typ string
	switch obj.Kind() {
	case "identifier":
		typ = locals[extract.Text(obj, w.source)]
	case "member_expression":
		if inner := obj.ChildByFieldName("object"); inner != nil && inner.Kind() == "this" {
			typ = w.members[extract.Text(obj.ChildByFieldName("property"), w.source)]
		}
	}
	if typ == "" {
		return ""
	}
	return typ + "." + prop
}

// emitNew records `new X()` as a call to X, so the instantiation shows up under
// X's callers - the C# and PHP lanes' shape.
func (w *walker) emitNew(n *sitter.Node, sourceQualified string) error {
	target := w.newTarget(n)
	if target == "" {
		return nil
	}
	line := extract.Line(n.StartPosition())
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified: sourceQualified,
		TargetQualified: target,
		Kind:            model.EdgeCalls,
		Line:            &line,
		Confidence:      extract.ConfidenceStatic,
	})
}
