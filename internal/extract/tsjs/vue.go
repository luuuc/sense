package tsjs

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// vue.go reads what a Vue app says in its scripts: the components it registers
// for every template. The .vue files themselves are read by component.go.

// emitRegistrations emits vue-component:Name plus its edge to the component for
// every `app.component('Name', X)`, where X is an imported component or
// `defineAsyncComponent(() => import('./X.vue'))`.
func (w *walker) emitRegistrations(root *sitter.Node) error {
	seen := map[string]bool{}
	return extract.WalkNamedDescendants(root, "call_expression", func(call *sitter.Node) error {
		name, value := w.registration(call)
		if name == "" || seen[name] {
			return nil
		}
		load := w.componentImport(value)
		if load == nil && (value.Kind() != "identifier" || w.imports[extract.Text(value, w.source)].module == "") {
			return nil
		}
		seen[name] = true
		qualified := extract.PrefixVueComponent + name
		line := extract.Line(call.StartPosition())
		if err := w.emit.Symbol(extract.EmittedSymbol{
			Name: name, Qualified: qualified, Kind: model.KindConstant, Visibility: "public", LineStart: line, LineEnd: line,
		}); err != nil {
			return err
		}
		if load != nil {
			return w.emitLazyComponent(load, qualified)
		}
		return w.emit.Edge(extract.EmittedEdge{
			SourceQualified: qualified, TargetQualified: extract.Text(value, w.source), Kind: model.EdgeCalls,
			Line: &line, Confidence: extract.ConfidenceConvention,
		})
	})
}

// registration reads the name and the component of `x.component('name', value)`.
func (w *walker) registration(call *sitter.Node) (name string, value *sitter.Node) {
	fn, args := call.ChildByFieldName("function"), call.ChildByFieldName("arguments")
	if fn == nil || args == nil || args.NamedChildCount() != 2 {
		return "", nil
	}
	written := args.NamedChild(0)
	if fn.Kind() != "member_expression" || written.Kind() != "string" {
		return "", nil
	}
	if extract.Text(fn.ChildByFieldName("property"), w.source) != "component" {
		return "", nil
	}
	return PascalCase(stringFragmentText(written, w.source)), args.NamedChild(1)
}

// componentImport returns the `import('./X.vue')` inside a value, or nil.
func (w *walker) componentImport(value *sitter.Node) *sitter.Node {
	var found *sitter.Node
	_ = extract.WalkNamedDescendants(value, "call_expression", func(call *sitter.Node) error {
		fn := call.ChildByFieldName("function")
		if fn != nil && fn.Kind() == "import" && ComponentName(w.loadedModule(call)) != "" {
			found = call
		}
		return nil
	})
	return found
}

// PascalCase writes a component's kebab-case name as a script writes it.
func PascalCase(name string) string {
	var b strings.Builder
	for _, part := range strings.Split(name, "-") {
		if part != "" {
			b.WriteString(strings.ToUpper(part[:1]) + part[1:])
		}
	}
	return b.String()
}
