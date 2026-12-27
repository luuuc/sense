package tsjs

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// A module often exports a function through a wrapper rather than plainly:
//
//	export const GET = withAuth(async () => listItems())
//	export const POST = defineRoute({ contract, useCase: createItem })
//
// The const stands for the functions it hands over. It owns the calls of the
// ones written there, references the ones named there, and calls the wrapper.
// What the wrapper does with them is not followed, nor is an options object
// held in a variable or nested in another.

// emitWrapped emits the edges of a const whose value is a call that is given a
// function or a name of the module.
func (w *walker) emitWrapped(value *sitter.Node, qualified string) error {
	if value == nil || value.Kind() != "call_expression" {
		return nil
	}
	var names []*sitter.Node
	writes := false
	w.eachGiven(value, func(n *sitter.Node) {
		switch n.Kind() {
		case "arrow_function", "function_expression", "generator_function", "method_definition":
			writes = true
		case "identifier", "shorthand_property_identifier":
			if w.isModuleName(extract.Text(n, w.source)) {
				names = append(names, n)
			}
		}
	})
	if !writes && len(names) == 0 {
		return nil
	}
	for _, n := range names {
		if err := w.emitGivenName(n, qualified); err != nil {
			return err
		}
	}
	if err := w.emitCall(value, qualified, nil); err != nil {
		return err
	}
	return w.walkBodyEdges(value, qualified)
}

// eachGiven visits what a call is given: its arguments, those of a call among
// them (`withLog(withAuth(fn))`), and the values of an options object.
func (w *walker) eachGiven(call *sitter.Node, visit func(*sitter.Node)) {
	args := call.ChildByFieldName("arguments")
	for i := uint(0); args != nil && i < args.NamedChildCount(); i++ {
		switch arg := args.NamedChild(i); arg.Kind() {
		case "call_expression":
			w.eachGiven(arg, visit)
		case "object":
			for j := uint(0); j < arg.NamedChildCount(); j++ {
				field := arg.NamedChild(j)
				if field.Kind() == "pair" {
					field = field.ChildByFieldName("value")
				}
				visit(field)
			}
		default:
			visit(arg)
		}
	}
}

// isModuleName reports a name the module imports or declares, so one that can
// have a symbol.
func (w *walker) isModuleName(name string) bool {
	_, imported := w.imports[name]
	return imported || w.moduleNames[name]
}

// emitGivenName references a name handed to a wrapper. A constant of the file
// is left to emitConstRefs, which the walk over the value runs.
func (w *walker) emitGivenName(n *sitter.Node, qualified string) error {
	name := extract.Text(n, w.source)
	if _, constant := w.pkgBindings[name]; constant && n.Kind() == "identifier" {
		return nil
	}
	line := extract.Line(n.StartPosition())
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified: qualified,
		TargetQualified: name,
		Kind:            model.EdgeReferences,
		Line:            &line,
		Confidence:      extract.ConfidenceConvention,
	})
}
