package tsjs

import (
	"maps"
	"slices"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// Next.js connects its parts by value and by address, not by call:
//
//   - `<form action={createOrder}>`, `formAction={...}` and `useAction(createOrder)`
//     hand a server action to code that runs it. The component gets a calls
//     edge to the action.
//   - `fetch("/api/orders", { method: "POST" })` and `useSWR("/api/orders")`
//     get a calls edge to `next-route:POST /api/orders`, which the resolver
//     binds to the POST export of the route file at that path
//     (resolve/nextjs.go).
//
// Only what is written on the spot counts: an address or a method built
// elsewhere emits nothing.

// nextActionHooks take a server action as their first argument.
var nextActionHooks = map[string]bool{
	"useAction": true, "useActionState": true, "useFormState": true,
}

// nextFetchers read an address given as their first argument. Only `fetch`
// takes a method; the SWR hooks read.
var nextFetchers = map[string]bool{
	"fetch": true, "useSWR": true, "useSWRImmutable": true, "useSWRInfinite": true,
}

// RequestNames lists the functions whose address argument links to a route, for
// the scan to find the files a changed route concerns.
func RequestNames() []string { return slices.Collect(maps.Keys(nextFetchers)) }

// emitNextCall emits the Next.js links of one call: the action a hook runs, or
// the routes a request reaches.
func (w *walker) emitNextCall(call *sitter.Node, source string) error {
	fn := call.ChildByFieldName("function")
	args := call.ChildByFieldName("arguments")
	if fn == nil || fn.Kind() != "identifier" || args == nil || args.NamedChildCount() == 0 {
		return nil
	}
	name := extract.Text(fn, w.source)
	switch {
	case nextActionHooks[name]:
		return w.emitActionRef(args.NamedChild(0), source)
	case nextFetchers[name]:
		method := "GET"
		if name == "fetch" {
			method = w.requestMethod(args.NamedChild(1))
		}
		if method == "" {
			return nil
		}
		return w.emitRequests(args.NamedChild(0), method, source)
	}
	return nil
}

// emitActionAttribute emits the action a form or button is given:
// `action={fn}` or `formAction={fn}`.
func (w *walker) emitActionAttribute(attr *sitter.Node, source string) error {
	name := extract.Text(attr.NamedChild(0), w.source)
	if name != "action" && name != "formAction" {
		return nil
	}
	value := attr.NamedChild(1)
	if value == nil || value.Kind() != "jsx_expression" {
		return nil
	}
	return w.emitActionRef(value.NamedChild(0), source)
}

// emitActionRef emits a calls edge to the function n names, `fn` or
// `fn.bind(null, id)`. A name the module neither imports nor declares is a
// local of the component, which has no symbol to bind.
func (w *walker) emitActionRef(n *sitter.Node, source string) error {
	if n != nil && n.Kind() == "call_expression" {
		member := n.ChildByFieldName("function")
		if member.Kind() != "member_expression" || extract.Text(member.ChildByFieldName("property"), w.source) != "bind" {
			return nil
		}
		n = member.ChildByFieldName("object")
	}
	if n == nil || n.Kind() != "identifier" {
		return nil
	}
	name := extract.Text(n, w.source)
	if !w.isModuleName(name) {
		return nil
	}
	return w.emitNextEdge(source, name, n)
}

// requestMethod reads the method from the options of a fetch: GET without one,
// "" when it is not written as a literal or the options come from elsewhere.
func (w *walker) requestMethod(options *sitter.Node) string {
	if options == nil {
		return "GET"
	}
	if options.Kind() != "object" {
		return ""
	}
	for i := uint(0); i < options.NamedChildCount(); i++ {
		field := options.NamedChild(i)
		switch field.Kind() {
		case "spread_element":
			return ""
		case "shorthand_property_identifier":
			if extract.Text(field, w.source) == "method" {
				return ""
			}
		case "pair":
			if key := field.ChildByFieldName("key"); extract.Text(key, w.source) == "method" {
				return strings.ToUpper(w.literalText(field.ChildByFieldName("value")))
			}
		}
	}
	return "GET"
}

// literalText is the text of a plain string, or "".
func (w *walker) literalText(n *sitter.Node) string {
	if n.Kind() != "string" {
		return ""
	}
	return stringFragmentText(n, w.source)
}

// emitRequests emits one edge for each address written in the first argument
// of a request. SWR takes null while an input is missing, and a function that
// returns the address: `id && "/api/x"`, `id ? "/api/x" : null`, `() => "/api/x"`.
func (w *walker) emitRequests(n *sitter.Node, method, source string) error {
	switch n.Kind() {
	case "string", "template_string":
		if route := w.routePath(n); route != "" {
			return w.emitNextEdge(source, extract.PrefixNextRoute+method+" "+route, n)
		}
		return nil
	case "arrow_function":
		return w.emitRequests(n.ChildByFieldName("body"), method, source)
	case "ternary_expression":
		if err := w.emitRequests(n.ChildByFieldName("consequence"), method, source); err != nil {
			return err
		}
		return w.emitRequests(n.ChildByFieldName("alternative"), method, source)
	case "binary_expression":
		return w.emitRequests(n.ChildByFieldName("right"), method, source)
	case "parenthesized_expression":
		return w.emitRequests(n.NamedChild(0), method, source)
	}
	return nil
}

// routePath reads the path of an address that starts with "/", without its
// query. A segment that is a whole `${}` becomes "*". A `${}` glued to the end
// of the path is taken for a query string, as in `/api/links${query}`; one
// glued anywhere else makes the address unknown.
func (w *walker) routePath(n *sitter.Node) string {
	var b strings.Builder
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if part := n.NamedChild(i); part.Kind() == "template_substitution" {
			b.WriteByte('*')
		} else {
			b.WriteString(extract.Text(part, w.source))
		}
	}
	route, _, _ := strings.Cut(b.String(), "?")
	route, _, _ = strings.Cut(route, "#")
	if !strings.HasPrefix(route, "/") || strings.ContainsAny(route, " \n") {
		return ""
	}
	if head := strings.TrimSuffix(route, "*"); !strings.HasSuffix(head, "/") {
		route = head
	}
	for segment := range strings.SplitSeq(route, "/") {
		if segment != "*" && strings.Contains(segment, "*") {
			return ""
		}
	}
	return strings.TrimSuffix(route, "/")
}

func (w *walker) emitNextEdge(source, target string, at *sitter.Node) error {
	line := extract.Line(at.StartPosition())
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified: source,
		TargetQualified: target,
		Kind:            model.EdgeCalls,
		Line:            &line,
		Confidence:      extract.ConfidenceConvention,
	})
}
