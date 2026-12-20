package rust

// receivers.go types call receivers from what the source writes down: a
// parameter's type, an Axum-style extractor pattern (`State(app):
// State<AppState>`), or an annotated `let`. The handler shape it exists for:
//
//	async fn create_order(State(app): State<AppState>) {
//	    app.orders.insert(&req).await?; // AppState.orders: Arc<dyn OrderRepo>
//	}
//
// A typed receiver binds `x.m()` to `Type::m`. A field chain off a typed root
// (`app.orders.insert`, `self.repo.find`) cannot be typed here, because the
// struct usually lives in another file: the edge keeps its surface text and
// carries FieldChain ("AppState.orders") for the resolver to walk through the
// struct-field table scan builds from composes edges. No inference beyond
// written types; an untyped receiver keeps the surface-text edge it had before.

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// receiverTypes maps a local name to the type its declaration names.
type receiverTypes map[string]string

// derefWrappers are the smart pointers a method call sees through.
var derefWrappers = map[string]bool{"Arc": true, "Box": true, "Rc": true}

// functionLocals types the receivers a function can name: its parameters and
// every annotated `let` in its body. The table is function-wide, not block
// scoped, matching the TS walker.
func (w *walker) functionLocals(fn *sitter.Node) receiverTypes {
	locals := receiverTypes{}
	if params := fn.ChildByFieldName("parameters"); params != nil {
		for i := uint(0); i < params.NamedChildCount(); i++ {
			p := params.NamedChild(i)
			if p.Kind() == "parameter" {
				w.bindPattern(locals, p.ChildByFieldName("pattern"), p.ChildByFieldName("type"))
			}
		}
	}
	// The visitor never errors, so neither does the walk.
	_ = extract.WalkNamedDescendants(fn.ChildByFieldName("body"), "let_declaration", func(d *sitter.Node) error {
		w.bindPattern(locals, d.ChildByFieldName("pattern"), d.ChildByFieldName("type"))
		return nil
	})
	// A local typed by a type parameter calls its bound trait, or nothing.
	bounds := w.typeParamBounds(fn)
	for name, typ := range locals {
		if bound, isParam := bounds[typ]; isParam {
			if bound == "" {
				delete(locals, name)
			} else {
				locals[name] = bound
			}
		}
	}
	return locals
}

// markerTraits bound a type without naming the methods called on it.
var markerTraits = map[string]bool{
	"Send": true, "Sync": true, "Sized": true, "Unpin": true, "Clone": true,
	"Copy": true, "Debug": true, "Default": true, "Display": true, "Eq": true,
	"PartialEq": true, "Hash": true, "Ord": true, "PartialOrd": true,
}

// typeParamBounds maps every type parameter in scope (the enclosing impl's,
// then the function's own) to the first trait its bounds name, from
// `<R: Repo>` and `where R: Repo` alike; "" when only marker traits bound it.
func (w *walker) typeParamBounds(fn *sitter.Node) map[string]string {
	bounds := map[string]string{}
	for _, owner := range []*sitter.Node{enclosingImpl(fn), fn} {
		if owner == nil {
			continue
		}
		if params := owner.ChildByFieldName("type_parameters"); params != nil {
			for i := uint(0); i < params.NamedChildCount(); i++ {
				p := params.NamedChild(i)
				if name := p.ChildByFieldName("name"); p.Kind() == "type_parameter" && name != nil {
					bounds[extract.Text(name, w.source)] = w.firstTraitBound(p.ChildByFieldName("bounds"))
				}
			}
		}
		w.whereBounds(owner, bounds)
	}
	return bounds
}

// whereBounds adds the owner's own `where` clause (never a nested item's).
func (w *walker) whereBounds(owner *sitter.Node, bounds map[string]string) {
	for i := uint(0); i < owner.NamedChildCount(); i++ {
		clause := owner.NamedChild(i)
		if clause.Kind() != "where_clause" {
			continue
		}
		for j := uint(0); j < clause.NamedChildCount(); j++ {
			p := clause.NamedChild(j)
			if trait := w.firstTraitBound(p.ChildByFieldName("bounds")); trait != "" {
				bounds[extract.Text(p.ChildByFieldName("left"), w.source)] = trait
			}
		}
	}
}

// enclosingImpl returns the impl block a method sits in, or nil.
func enclosingImpl(fn *sitter.Node) *sitter.Node {
	if list := fn.Parent(); list != nil && list.Kind() == "declaration_list" {
		if impl := list.Parent(); impl != nil && impl.Kind() == "impl_item" {
			return impl
		}
	}
	return nil
}

// firstTraitBound returns the first non-marker trait in a trait_bounds node.
func (w *walker) firstTraitBound(bounds *sitter.Node) string {
	if bounds == nil {
		return ""
	}
	for i := uint(0); i < bounds.NamedChildCount(); i++ {
		if name := repoTypeName(w.traitRef(bounds.NamedChild(i))); name != "" && !markerTraits[name] {
			return name
		}
	}
	return ""
}

// bindPattern records the type of the name a pattern binds. An identifier
// (`mut` included: the grammar keeps it beside the pattern) takes the declared
// type; an extractor pattern `State(app)` takes
// its wrapper's single generic argument (`State<AppState>` gives AppState).
func (w *walker) bindPattern(locals receiverTypes, pattern, typ *sitter.Node) {
	if pattern == nil || typ == nil {
		return
	}
	switch pattern.Kind() {
	case "identifier":
		if t := w.receiverTypeName(typ); t != "" {
			locals[extract.Text(pattern, w.source)] = t
		}
	case "tuple_struct_pattern":
		inner := extractorBinding(pattern)
		arg := singleTypeArgument(typ)
		if inner != nil && arg != nil {
			w.bindPattern(locals, inner, arg)
		}
	}
}

// extractorBinding returns the one sub-pattern of `Wrapper(x)`, or nil when
// the pattern destructures more than one value (nested tuples stop here).
func extractorBinding(pattern *sitter.Node) *sitter.Node {
	var binding *sitter.Node
	for i := uint(0); i < pattern.NamedChildCount(); i++ {
		c := pattern.NamedChild(i)
		if pattern.FieldNameForNamedChild(uint32(i)) == "type" {
			continue
		}
		if binding != nil {
			return nil
		}
		binding = c
	}
	return binding
}

// singleTypeArgument returns T from `Wrapper<T>`, or nil for anything else.
func singleTypeArgument(typ *sitter.Node) *sitter.Node {
	if typ.Kind() != "generic_type" {
		return nil
	}
	args := typ.ChildByFieldName("type_arguments")
	if args == nil || args.NamedChildCount() != 1 {
		return nil
	}
	return args.NamedChild(0)
}

// receiverTypeName names the repo type a value of this declared type calls
// methods on: references and Arc/Box/Rc are seen through, `dyn Trait` and
// `impl Trait` name their trait, a generic `Foo<T>` names Foo. Primitives and
// std types name nothing; a type parameter is mapped to its bound later.
func (w *walker) receiverTypeName(t *sitter.Node) string {
	source := w.source
	for t != nil {
		switch t.Kind() {
		case "reference_type":
			t = t.ChildByFieldName("type")
		case "bounded_type":
			t = t.NamedChild(0) // `dyn Repo + Send`: the first bound is the trait
		case "dynamic_type", "abstract_type": // `dyn Trait`, `impl Trait`
			t = t.ChildByFieldName("trait")
		case "generic_type":
			base := unwrapTypeName(t.ChildByFieldName("type"), source)
			if !derefWrappers[base] {
				return repoTypeName(base)
			}
			t = singleTypeArgument(t)
		case "type_identifier", "scoped_type_identifier":
			return repoTypeName(w.traitRef(t))
		default:
			return ""
		}
	}
	return ""
}

func repoTypeName(name string) string {
	if rustPrimitives[name] || rustStdTypes[name] {
		return ""
	}
	return name
}

// typedCall types a `recv.method()` callee. A typed local gives `Type::method`;
// a field chain off a typed local or `self` gives the surface text plus the
// chain for the resolver. ok is false when the receiver has no written type.
func (w *walker) typedCall(fn *sitter.Node, implType string, locals receiverTypes) (target, chain string, ok bool) {
	method := extract.Text(fn.ChildByFieldName("field"), w.source)
	recv := fn.ChildByFieldName("value")
	if method == "" || recv == nil {
		return "", "", false
	}
	var fields []string
	for recv.Kind() == "field_expression" {
		fields = append([]string{extract.Text(recv.ChildByFieldName("field"), w.source)}, fields...)
		recv = recv.ChildByFieldName("value")
	}
	var root string
	switch recv.Kind() {
	case "identifier":
		root = locals[extract.Text(recv, w.source)]
	case "self":
		if len(fields) > 0 { // bare self.m() keeps the trait-aware path in rust.go
			root = implType
		}
	}
	if root == "" {
		return "", "", false
	}
	if len(fields) == 0 {
		return root + "::" + method, "", true
	}
	return extract.Text(fn, w.source), root + "." + strings.Join(fields, "."), true
}
