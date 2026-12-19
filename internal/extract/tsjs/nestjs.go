package tsjs

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// NestJS wiring, read from literal syntax only, the rule Laravel's container
// follows (extract/php/laravel.go): a computed token, a factory or a
// forwardRef emits nothing rather than a guess.
//
//   - `@UseGuards(GqlAuthGuard)` (and the interceptor, filter and pipe
//     decorators) on a class or method emits a calls edge from the decorated
//     symbol to each class argument. Nest runs the guard; nothing calls it.
//   - `{ provide: T, useClass: C }` / `useExisting: C` emits the synthetic
//     `nest-provider:T` symbol plus a calls edge to C, and an `@Inject(T)`
//     constructor parameter emits a calls edge from its class to the same
//     symbol, closing Consumer -> nest-provider:T -> C. The symbol is
//     emitted per providing file, so a token two modules provide is two
//     same-named symbols and an injection picks one, as with laravel-binding.

// emitNestWiring emits the enhancer edges of a class and its methods, and
// the class's @Inject(token) consumption edges.
func (w *walker) emitNestWiring(class *sitter.Node, classQualified string) error {
	if err := w.emitEnhancers(class, classQualified); err != nil {
		return err
	}
	body := class.ChildByFieldName("body")
	for i := uint(0); i < body.NamedChildCount(); i++ {
		m := body.NamedChild(i)
		if m == nil || m.Kind() != "method_definition" {
			continue
		}
		name := extract.Text(m.ChildByFieldName("name"), w.source)
		if err := w.emitEnhancers(m, classQualified+"."+name); err != nil {
			return err
		}
		if name == "constructor" {
			if err := w.emitInjections(m.ChildByFieldName("parameters"), classQualified); err != nil {
				return err
			}
		}
	}
	return nil
}

// emitEnhancers emits a calls edge from source to each class an enhancer
// decorator on n names.
func (w *walker) emitEnhancers(n *sitter.Node, source string) error {
	for _, d := range decoratorsOf(n) {
		name, args := decoratorCall(d, w.source)
		if !model.NestEnhancerDecorators[name] {
			continue
		}
		for i := uint(0); i < args.NamedChildCount(); i++ {
			if target := w.enhancerClass(args.NamedChild(i)); target != "" {
				if err := w.emitNestEdge(source, target, d); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// emitInjections emits a calls edge from the class to nest-provider:T for
// each `@Inject(T)` constructor parameter.
func (w *walker) emitInjections(params *sitter.Node, classQualified string) error {
	for i := uint(0); i < params.NamedChildCount(); i++ {
		for _, d := range decoratorsOf(params.NamedChild(i)) {
			name, args := decoratorCall(d, w.source)
			if name != "Inject" || args.NamedChildCount() == 0 {
				continue
			}
			if token := w.providerToken(args.NamedChild(0)); token != "" {
				if err := w.emitNestEdge(classQualified, nestProvider(token), d); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// emitProviderSwaps emits nest-provider:T plus its edge to the class for
// every literal `{ provide: T, useClass|useExisting: C }` object in the file.
func (w *walker) emitProviderSwaps(root *sitter.Node) error {
	emitted := map[string]bool{}
	return extract.WalkNamedDescendants(root, "object", func(obj *sitter.Node) error {
		token, impl := w.providerSwap(obj)
		if token == "" || impl == "" {
			return nil
		}
		qualified := nestProvider(token)
		if !emitted[qualified] {
			emitted[qualified] = true
			line := extract.Line(obj.StartPosition())
			if err := w.emit.Symbol(extract.EmittedSymbol{
				Name:       token,
				Qualified:  qualified,
				Kind:       model.KindConstant,
				Visibility: "public",
				LineStart:  line,
				LineEnd:    line,
			}); err != nil {
				return err
			}
		}
		return w.emitNestEdge(qualified, impl, obj)
	})
}

// providerSwap reads a provider object's token and the class it swaps in.
func (w *walker) providerSwap(obj *sitter.Node) (token, impl string) {
	for i := uint(0); i < obj.NamedChildCount(); i++ {
		pair := obj.NamedChild(i)
		if pair == nil || pair.Kind() != "pair" {
			continue
		}
		key := extract.Text(pair.ChildByFieldName("key"), w.source)
		value := pair.ChildByFieldName("value")
		switch {
		case key == "provide":
			token = w.providerToken(value)
		case model.NestProviderSwapKeys[key] && value != nil && value.Kind() == "identifier":
			impl = extract.Text(value, w.source)
		}
	}
	return token, impl
}

func (w *walker) emitNestEdge(source, target string, at *sitter.Node) error {
	line := extract.Line(at.StartPosition())
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified: source,
		TargetQualified: target,
		Kind:            model.EdgeCalls,
		Line:            &line,
		Confidence:      extract.ConfidenceConvention,
	})
}

func nestProvider(token string) string { return extract.PrefixNestProvider + token }

// providerToken reads a token written as an identifier or a string literal.
func (w *walker) providerToken(n *sitter.Node) string {
	switch n.Kind() {
	case "identifier":
		return extract.Text(n, w.source)
	case "string":
		return stringFragmentText(n, w.source)
	}
	return ""
}

// enhancerClass names the class an enhancer argument applies: `Guard` or
// `new Guard()`.
func (w *walker) enhancerClass(arg *sitter.Node) string {
	if arg != nil && arg.Kind() == "identifier" {
		return extract.Text(arg, w.source)
	}
	return w.newTarget(arg)
}

// decoratorsOf returns the decorators attached to a class, method or
// parameter: its own decorator children, those of a wrapping export
// statement, and, inside a class body, the decorator siblings before it. A
// comment between a decorator and its method ends the run.
func decoratorsOf(n *sitter.Node) []*sitter.Node {
	var out []*sitter.Node
	collect := func(p *sitter.Node) {
		for i := uint(0); i < p.NamedChildCount(); i++ {
			if c := p.NamedChild(i); c != nil && c.Kind() == "decorator" {
				out = append(out, c)
			}
		}
	}
	collect(n)
	if p := n.Parent(); p != nil && p.Kind() == "export_statement" {
		collect(p)
	}
	for s := n.PrevNamedSibling(); s != nil && s.Kind() == "decorator"; s = s.PrevNamedSibling() {
		out = append(out, s)
	}
	return out
}

// decoratorCall returns the called name and argument list of `@Name(...)`;
// a bare `@Name` or a member decorator returns "".
func decoratorCall(d *sitter.Node, source []byte) (string, *sitter.Node) {
	call := d.NamedChild(0)
	if call.Kind() != "call_expression" {
		return "", nil
	}
	fn := call.ChildByFieldName("function")
	if fn.Kind() != "identifier" {
		return "", nil
	}
	return extract.Text(fn, source), call.ChildByFieldName("arguments")
}
