// Package java is the dedicated Java walker. The table-driven langspec pass
// declares no field node kind: a Spring service holding `private final
// PaymentGateway payments` records no relationship to PaymentGateway, and a
// call through it (`payments.charge()`) names a variable, so it binds by bare
// name to whichever `charge` the resolver reaches first.
//
// This package emits those two shapes, and the types a class's parents are
// written with (generics.go): the holder edge a field or a record component
// declares, and every call, with its receiver replaced by the type
// the source writes for it. It mirrors the Kotlin lane
// (internal/extract/kotlin). langspec keeps the "java" key, the symbols,
// inheritance, imports and mentions, and composes this walker in
// (internal/extract/langspec/java.go).
package java

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// Walk streams the composes and calls edges of one parsed Java file.
func Walk(root *sitter.Node, source []byte, emit extract.Emitter) error {
	if root == nil {
		return nil
	}
	w := &walker{source: source, emit: emit, imports: Imports(root, source)}
	w.staticNames, w.staticStars = staticImports(root, source)
	// A half-written class can leave its variables at the file's level.
	file := &class{indexed: true, methods: w.methodNames(root), fields: &scope{}}
	return w.walkMembers(root, code{class: file, vars: file.fields})
}

// walker carries the per-file state. staticNames holds the names the file imports
// one by one from another class (`import static util.Texts.slug`), each with
// that class; staticStars the classes it imports whole (`import static util.Texts.*`).
type walker struct {
	source      []byte
	emit        extract.Emitter
	staticNames map[string]string
	staticStars []string
	imports     []extract.Using
}

func (w *walker) text(n *sitter.Node) string { return extract.Text(n, w.source) }

// class is one class body around the code being walked. The file itself is
// the outermost, with no name.
type class struct {
	name    string // as written, "" for an anonymous class
	indexed bool   // langspec indexes its methods, under qualified
	// qualified is the symbol its methods are indexed under. An anonymous
	// class in a field initializer has the enclosing class's.
	qualified string
	// typ is the type a call on `this` reaches when the body does not declare
	// the method: the class itself, or what an anonymous class constructs.
	typ     string
	super   string // the superclass as written, or ""
	derived bool   // it extends or implements something it may inherit from
	methods map[string]bool
	holds   map[string]bool // the types its fields and constructors take
	fields  *scope
	outer   *class
}

// code is where the walk stands: the symbol that owns the calls it finds, the
// class around it, and the variables in scope.
type code struct {
	src   string
	class *class
	vars  *scope
}

// classBodies are the class declarations langspec indexes.
var classBodies = map[string]bool{
	"class_declaration": true, "interface_declaration": true,
	"enum_declaration": true, "record_declaration": true,
}

// walkClass emits a class's holder edges, then walks its members. A class
// declared inside a method is not indexed: its calls belong to that method,
// and nothing is said to hold its fields.
func (w *walker) walkClass(n *sitter.Node, c code, indexed bool) error {
	cl := &class{
		name:    w.text(n.ChildByFieldName("name")),
		indexed: indexed,
		methods: map[string]bool{},
		holds:   map[string]bool{},
		outer:   c.class,
	}
	vars := w.declareTypeParameters(n, c.vars)
	cl.super = w.typeName(firstChild(n.ChildByFieldName("superclass")), vars)
	cl.derived = cl.super != "" || n.ChildByFieldName("interfaces") != nil || childOfKind(n, "extends_interfaces") != nil
	cl.typ = cl.super
	if indexed {
		cl.qualified = join(c.class.qualified, cl.name)
		cl.typ = cl.qualified
		c.src = cl.qualified
		if err := w.emitParentArguments(n, cl, vars); err != nil {
			return err
		}
	}
	body := n.ChildByFieldName("body")
	return w.walkBody(body, cl, fieldDecls(n, body), code{src: c.src, class: cl, vars: vars})
}

// walkAnonymous walks the body of `new Task() { ... }` or of an enum
// constant. langspec indexes its methods under the enclosing class when it
// sits in a field initializer, and not at all inside a method.
func (w *walker) walkAnonymous(body *sitter.Node, typ string, c code) error {
	cl := &class{
		indexed: c.class.indexed && c.src == c.class.qualified, qualified: c.class.qualified,
		typ: typ, super: typ, outer: c.class,
	}
	c.class = cl
	return w.walkBody(body, cl, fieldDecls(nil, body), c)
}

// walkBody opens the class's own scope with its fields in it, then walks the
// members.
func (w *walker) walkBody(body *sitter.Node, cl *class, fields []*sitter.Node, c code) error {
	cl.fields = &scope{outer: c.vars}
	c.vars = cl.fields
	cl.methods = w.methodNames(body)
	for _, decl := range fields {
		w.declare(decl, c)
		if cl.indexed && cl.name != "" {
			if err := w.emitHolds(decl, cl, w.heldType(declaredType(decl), c.vars)); err != nil {
				return err
			}
		}
	}
	if err := w.emitMemberTypes(fields, body, c); err != nil {
		return err
	}
	return w.walkMembers(body, c)
}

// walkMembers walks what a class body, or the file, declares. What is neither
// a class nor a method is an initializer, which runs with the class: its calls
// belong to the class symbol.
func (w *walker) walkMembers(body *sitter.Node, c code) error {
	for _, m := range members(body) {
		var err error
		switch {
		case classBodies[m.Kind()]:
			err = w.walkClass(m, c, c.class.indexed)
		case isMethod(m.Kind()):
			err = w.walkMethod(m, c)
		default:
			err = w.visit(m, c)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) walkMethod(n *sitter.Node, c code) error {
	if c.class.indexed {
		c.src = join(c.class.qualified, w.text(n.ChildByFieldName("name")))
	}
	c.vars = w.declareTypeParameters(n, c.vars)
	params := n.ChildByFieldName("parameters")
	if n.Kind() == "constructor_declaration" {
		if err := w.emitTaken(params, c); err != nil {
			return err
		}
	}
	w.declareParameters(params, c)
	return w.walkCode(n.ChildByFieldName("body"), c)
}

// emitTaken records what a constructor takes and no field of the class shows:
// it is handed to the parent, or read once. A parameter of the parent's type is
// a copy constructor's (`AssetInfo(Asset a)`), as is one of the class's own.
func (w *walker) emitTaken(params *sitter.Node, c code) error {
	cl := c.class
	if !cl.indexed || cl.name == "" {
		return nil
	}
	for _, p := range children(params) {
		typ := w.heldType(declaredType(p), c.vars)
		if typ == cl.super || cl.holds[typ] {
			continue
		}
		if err := w.emitHolds(p, cl, typ); err != nil {
			return err
		}
	}
	return nil
}

// emitHolds records what cl holds through one declaration.
func (w *walker) emitHolds(decl *sitter.Node, cl *class, typ string) error {
	cl.holds[typ] = true
	return w.emitTyped(decl, cl, typ, model.EdgeComposes)
}

func (w *walker) emitCall(at *sitter.Node, src string, t target) error {
	if src == "" || t.name == "" {
		return nil
	}
	return w.emit.Edge(edgeAt(at, extract.EmittedEdge{
		SourceQualified: src, TargetQualified: t.name,
		Kind: model.EdgeCalls, Confidence: t.confidence, FieldChain: t.chain,
	}))
}

func edgeAt(at *sitter.Node, e extract.EmittedEdge) extract.EmittedEdge {
	line := extract.Line(at.StartPosition())
	e.Line = &line
	return e
}

func isMethod(kind string) bool {
	return kind == "method_declaration" || kind == "constructor_declaration"
}

// members lists what a body declares. An enum keeps its methods one level
// deeper than its constants, and a syntax error may swallow some.
func members(body *sitter.Node) []*sitter.Node {
	var out []*sitter.Node
	for _, m := range children(body) {
		if m.Kind() == "enum_body_declarations" || m.Kind() == "ERROR" {
			out = append(out, members(m)...)
			continue
		}
		out = append(out, m)
	}
	return out
}

func (w *walker) methodNames(body *sitter.Node) map[string]bool {
	out := map[string]bool{}
	for _, m := range members(body) {
		if m.Kind() == "method_declaration" {
			out[w.text(m.ChildByFieldName("name"))] = true
		}
	}
	return out
}

// fieldDecls lists the declarations a class holds its collaborators through:
// a record's components, then the fields of the body.
func fieldDecls(decl, body *sitter.Node) []*sitter.Node {
	var out []*sitter.Node
	if decl != nil {
		out = children(decl.ChildByFieldName("parameters"))
	}
	for _, m := range members(body) {
		if m.Kind() == "field_declaration" || m.Kind() == "constant_declaration" {
			out = append(out, m)
		}
	}
	return out
}

// staticImports reads what `import static` brings in: each name of
// `import static a.B.name;` with the class it comes from, and the classes of
// `import static a.B.*;`.
func staticImports(root *sitter.Node, source []byte) (names map[string]string, stars []string) {
	names = map[string]string{}
	for _, n := range children(root) {
		if n.Kind() != "import_declaration" || n.ChildCount() < 2 || n.Child(1).Kind() != "static" {
			continue
		}
		id := childOfKind(n, "scoped_identifier")
		switch {
		case id == nil:
		case childOfKind(n, "asterisk") != nil:
			stars = append(stars, extract.Text(id, source))
		default:
			names[extract.Text(id.ChildByFieldName("name"), source)] = extract.Text(id.ChildByFieldName("scope"), source)
		}
	}
	return names, stars
}

func join(scope, name string) string {
	if scope == "" {
		return name
	}
	return scope + "." + name
}

// children lists n's named children. A comment is one to the grammar wherever
// it sits (`(/* why */ (Pay) o)`), so it is skipped; a missing node has none.
func children(n *sitter.Node) []*sitter.Node {
	if n == nil {
		return nil
	}
	out := make([]*sitter.Node, 0, n.NamedChildCount())
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if c := n.NamedChild(i); c.Kind() != "line_comment" && c.Kind() != "block_comment" {
			out = append(out, c)
		}
	}
	return out
}

// firstChild is n's first named child, or nil.
func firstChild(n *sitter.Node) *sitter.Node {
	if all := children(n); len(all) > 0 {
		return all[0]
	}
	return nil
}

func childOfKind(n *sitter.Node, kind string) *sitter.Node {
	for _, c := range children(n) {
		if c.Kind() == kind {
			return c
		}
	}
	return nil
}
