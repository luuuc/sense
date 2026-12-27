package golang

// func_values.go finds the functions used without being called: passed as an
// argument, stored, returned. `r.POST("/orders", h.Create)` references Create.
// A field read (`h.name`) is written the same way and a name may be declared in
// another file, so only the resolver can tell (resolve/go_fields.go): what turns
// out not to be a function gives no edge.

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// emitFuncValues emits a references edge for each function used as a value
// below node, or a calls edge when gin will call it, once per function, unless
// source calls it itself.
func (w *walker) emitFuncValues(node *sitter.Node, source string, types map[string]localType, locals map[string]bool) error {
	seen := map[string]bool{}
	_ = extract.WalkNamedDescendants(node, "call_expression", func(c *sitter.Node) error {
		seen[extract.Text(c.ChildByFieldName("function"), w.source)] = true
		return nil
	})
	var err error
	walkNamed(node, func(n *sitter.Node) {
		if err != nil || !isValue(n) {
			return
		}
		text, kind := extract.Text(n, w.source), model.EdgeReferences
		if w.isGinHandler(n) {
			kind = model.EdgeCalls
		}
		if seen[text] || seen[string(kind)+" "+text] {
			return
		}
		seen[string(kind)+" "+text] = true
		target, ok := w.funcValue(n, types, locals)
		if !ok {
			return
		}
		line := extract.Line(n.StartPosition())
		err = w.emit.Edge(extract.EmittedEdge{
			SourceQualified:  source,
			TargetQualified:  target.qualified,
			Kind:             kind,
			Line:             &line,
			Confidence:       extract.ConfidenceStatic,
			TargetImportPath: target.importPath,
			TargetInPackage:  target.inPackage,
			FieldChain:       target.fieldChain,
		})
	})
	return err
}

// isValue reports whether a name or a selector stands where a value is used. The
// key of a keyed element is a field name.
func isValue(n *sitter.Node) bool {
	if n.Kind() != "identifier" && n.Kind() != "selector_expression" {
		return false
	}
	parent := n.Parent()
	switch parent.Kind() {
	case "argument_list", "expression_list", "send_statement":
		return true
	case "literal_element":
		pair := parent.Parent()
		return pair.Kind() != "keyed_element" || pair.NamedChild(0).Id() != parent.Id()
	}
	return false
}

// funcValue returns what a value would name if it is a function. A local, a
// constant or a variable of the file, and what hangs off one of an unknown type,
// is none.
func (w *walker) funcValue(n *sitter.Node, types map[string]localType, locals map[string]bool) (target emitTarget, ok bool) {
	text := extract.Text(n, w.source)
	if n.Kind() == "identifier" {
		known := locals[text] || goBuiltins[text] || w.pkgBindings[text] != ""
		return emitTarget{qualified: w.qualify(text), inPackage: text}, !known
	}
	operand := n.ChildByFieldName("operand")
	if chain, importPath := w.fieldChain(operand, types); chain != "" {
		return emitTarget{qualified: text, importPath: importPath, fieldChain: chain}, true
	}
	for operand != nil && operand.Kind() == "parenthesized_expression" { // (*Handler).Create
		operand = operand.NamedChild(0)
		if operand != nil && operand.Kind() == "unary_expression" && extract.Text(operand.ChildByFieldName("operator"), w.source) == "*" {
			operand = operand.ChildByFieldName("operand")
		}
	}
	if operand == nil || operand.Kind() != "identifier" {
		return emitTarget{}, false
	}
	name, member := extract.Text(operand, w.source), extract.Text(n.ChildByFieldName("field"), w.source)
	if locals[name] || w.pkgBindings[name] != "" {
		return emitTarget{}, false
	}
	if path, imported := w.imports[name]; imported {
		return emitTarget{qualified: text, importPath: path, inPackage: member}, true
	}
	return emitTarget{qualified: w.qualify(name) + "." + member, inPackage: name + "." + member}, true
}
