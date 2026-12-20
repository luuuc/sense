package rust

// axum.go reads Axum's route table and injected state.
//
// A handler is never called by name: `.route("/binds", get(binds))` hands it
// to the router. Each handler a method router takes becomes a calls edge from
// the function that builds the router, so the route table reaches it and
// dead-code analysis sees it used. A handler's `State<T>`/`Extension<T>`
// parameters compose T. Both only fire in a file that imports from axum:
// `get(key)` and `State<T>` mean nothing in particular anywhere else.

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// importsAxum reports whether a file's `use` table brings anything in from
// the axum crate.
func importsAxum(uses useTable) bool {
	for _, path := range uses {
		if path == "axum" || strings.HasPrefix(path, "axum::") {
			return true
		}
	}
	return false
}

// emitRouteHandlers emits a calls edge from source to each handler a route
// call names: `get(h)`, `get(a).post(b)`, `on(filter, h)`, `.fallback(h)`.
func (w *walker) emitRouteHandlers(call, fn *sitter.Node, source string) error {
	if !w.axum {
		return nil
	}
	args := call.ChildByFieldName("arguments")
	if args == nil || args.NamedChildCount() == 0 {
		return nil
	}
	var handler *sitter.Node
	switch name := calleeName(fn, w.source); {
	case model.AxumMethodRouters[name] && w.isMethodRouter(fn):
		handler = args.NamedChild(0)
	case name == model.AxumFilteredRouter && w.isMethodRouter(fn):
		handler = args.NamedChild(args.NamedChildCount() - 1)
	case name == model.AxumFallback && fn.Kind() == "field_expression":
		handler = args.NamedChild(0)
	}
	if handler == nil || (handler.Kind() != "identifier" && handler.Kind() != "scoped_identifier") {
		return nil // a closure, a handler built by a call, a service
	}
	target := extract.Text(handler, w.source)
	line := extract.Line(handler.StartPosition())
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified:  source,
		TargetQualified:  target,
		Kind:             model.EdgeCalls,
		Line:             &line,
		Confidence:       extract.ConfidenceStatic,
		TargetImportPath: w.callPath(target, source, "", handler.Kind() == "identifier"),
	})
}

// calleeName is the last segment of a call's function: `get`, `routing::get`
// and `x.get` all give "get".
func calleeName(fn *sitter.Node, source []byte) string {
	switch fn.Kind() {
	case "identifier":
		return extract.Text(fn, source)
	case "scoped_identifier":
		return extract.Text(fn.ChildByFieldName("name"), source)
	case "field_expression":
		return extract.Text(fn.ChildByFieldName("field"), source)
	}
	return ""
}

// isMethodRouter reports whether a route call's function is axum's: a name
// imported from axum (`get`), a path through axum (`axum::routing::get`,
// `routing::get` under `use axum::routing`), or a method chained on another
// method router (`get(a).post(b)`).
func (w *walker) isMethodRouter(fn *sitter.Node) bool {
	switch fn.Kind() {
	case "identifier", "scoped_identifier":
		return strings.HasPrefix(w.importPath(extract.Text(fn, w.source))+"::", "axum::")
	case "field_expression":
		recv := fn.ChildByFieldName("value")
		if recv.Kind() != "call_expression" {
			return false
		}
		inner := recv.ChildByFieldName("function")
		name := calleeName(inner, w.source)
		return (model.AxumMethodRouters[name] || name == model.AxumFilteredRouter) && w.isMethodRouter(inner)
	}
	return false
}

// emitInjectedState emits a composes edge from a handler to the T of each
// `State<T>` or `Extension<T>` parameter.
func (w *walker) emitInjectedState(fn *sitter.Node, source string) error {
	if !w.axum {
		return nil
	}
	params := fn.ChildByFieldName("parameters")
	if params == nil {
		return nil
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		if p.Kind() != "parameter" {
			continue
		}
		if err := w.emitInjected(p.ChildByFieldName("type"), source); err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) emitInjected(typ *sitter.Node, source string) error {
	if typ == nil || typ.Kind() != "generic_type" {
		return nil
	}
	if !model.AxumInjectors[lastSegment(extract.Text(typ.ChildByFieldName("type"), w.source))] {
		return nil
	}
	inner := singleTypeArgument(typ)
	if inner == nil {
		return nil
	}
	target := w.receiverTypeName(inner)
	if target == "" {
		return nil
	}
	line := extract.Line(typ.StartPosition())
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified:  source,
		TargetQualified:  target,
		Kind:             model.EdgeComposes,
		Line:             &line,
		Confidence:       extract.ConfidenceConvention,
		TargetImportPath: w.importPath(target),
	})
}
