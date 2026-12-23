// Package swift extracts symbols and edges from Swift source.
//
// A type (class, struct, enum, actor, protocol) and a typealias are symbols,
// and so are functions and computed properties: `var body: some View { ... }`
// is where a SwiftUI view makes its calls. An extension is not a symbol: it
// adds members to the type it names, which may live in another file. Code
// that runs outside any function (an init, a stored property's initializer)
// calls from the type that runs it.
package swift

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/grammars"
	"github.com/luuuc/sense/internal/model"
)

// Extractor implements extract.Extractor for Swift.
type Extractor struct{}

// Grammar returns the tree-sitter Swift grammar.
func (Extractor) Grammar() *sitter.Language { return grammars.Swift() }

// Language returns the language key this extractor extracts.
func (Extractor) Language() string { return "swift" }

// Extensions returns the file extensions this extractor claims.
func (Extractor) Extensions() []string { return []string{".swift"} }

// Tier reports Swift's current support tier.
func (Extractor) Tier() extract.Tier { return extract.TierStandard }

// Extract walks one parsed Swift file.
func (Extractor) Extract(tree *sitter.Tree, source []byte, _ string, emit extract.Emitter) error {
	if tree == nil {
		return nil
	}
	w := &walker{source: source, emit: emit, types: fileTypes{
		members: map[string]map[string]member{}, supers: map[string]string{}, asked: map[string]bool{},
	}}
	w.collect(tree.RootNode(), scope{})
	if err := w.walkChildren(tree.RootNode(), scope{}); err != nil {
		return err
	}
	return w.harvest(tree.RootNode())
}

func init() { extract.Register(Extractor{}) }

type walker struct {
	source []byte
	emit   extract.Emitter
	types  fileTypes
	// generics is what the type being read calls its parameters: ViewModel is
	// a CartModel inside `struct Cart<ViewModel: CartModel>`.
	generics generics
}

// scope is where a declaration sits: the qualified name of the type around
// it ("" at the top level), and the visibility a member takes when it writes
// none (a `private extension` makes its members private).
type scope struct {
	typ        string
	visibility string
}

func (s scope) qualify(name string) string {
	if s.typ == "" {
		return name
	}
	return s.typ + "." + name
}

func (w *walker) walkChildren(n *sitter.Node, s scope) error {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if err := w.walk(n.NamedChild(i), s); err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) walk(n *sitter.Node, s scope) error {
	switch n.Kind() {
	case "import_declaration":
		return w.edge(n, "", w.text(childOfKind(n, "identifier")), model.EdgeImports, extract.ConfidenceStatic)
	case "class_declaration", "protocol_declaration":
		return w.walkType(n, s)
	case "typealias_declaration":
		return w.symbol(n, s, w.text(n.ChildByFieldName("name")), model.KindType)
	case "function_declaration", "protocol_function_declaration":
		return w.walkFunc(n, s)
	case "property_declaration", "protocol_property_declaration":
		return w.walkProperty(n, s)
	case "init_declaration", "deinit_declaration", "subscript_declaration":
		return w.walkCode(n, s)
	case "enum_entry":
		return w.walkCases(n, s)
	case "macro_invocation":
		return nil // `#Preview { ... }` declares nothing and has no name to call from
	}
	return w.walkChildren(n, s)
}

// typeKinds maps the keyword of a class_declaration, the one node the
// grammar gives every type declaration, to its symbol kind. "extension" is
// absent: an extension declares no type.
var typeKinds = map[string]model.SymbolKind{
	"class": model.KindClass, "struct": model.KindClass, "actor": model.KindClass,
	"enum": model.KindType, "protocol": model.KindInterface,
}

// walkType emits a type and its conformances, then its members under its
// name. An extension's members go under the type it extends; an extension of
// a sugared type (`extension [Order]`) names no type, so its members are not
// indexed.
func (w *walker) walkType(n *sitter.Node, s scope) error {
	kind, declares := typeKinds[w.text(n.ChildByFieldName("declaration_kind"))]
	name := w.typeName(n.ChildByFieldName("name"))
	if name == "" {
		return nil
	}
	defer w.enter(n)()
	inner := scope{typ: s.qualify(name)}
	if declares {
		if err := w.symbol(n, s, name, kind); err != nil {
			return err
		}
	} else {
		inner.visibility = w.visibility(n, "")
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		spec := n.NamedChild(i)
		if spec.Kind() != "inheritance_specifier" {
			continue
		}
		base := w.typeName(spec.ChildByFieldName("inherits_from"))
		if err := w.edge(spec, inner.typ, base, model.EdgeInherits, extract.ConfidenceStatic); err != nil {
			return err
		}
	}
	if body := n.ChildByFieldName("body"); body != nil {
		return w.walkChildren(body, inner)
	}
	return nil
}

// walkFunc emits a function and the calls it makes. An operator (`static
// func ==`) is no symbol, being called by no name: its calls belong to the
// type.
func (w *walker) walkFunc(n *sitter.Node, s scope) error {
	name := n.ChildByFieldName("name")
	if name == nil || name.Kind() != "simple_identifier" {
		return w.walkCode(n, s)
	}
	if err := w.harvestSignature(n, s.qualify(w.name(name))); err != nil {
		return err
	}
	return w.walkCallable(n, s, w.name(name))
}

// walkProperty emits a computed property, or a protocol's property
// requirement, as the function it is. A stored property is no symbol but
// what its type holds.
func (w *walker) walkProperty(n *sitter.Node, s scope) error {
	if w.isStored(n) {
		return w.walkStored(n, s)
	}
	return w.walkCallable(n, s, w.propertyName(n))
}

// isStored reports whether a property is storage of its type, so has no
// symbol. An `@Entry` one only looks it.
func (w *walker) isStored(n *sitter.Node) bool {
	return n.Kind() == "property_declaration" && n.ChildByFieldName("computed_value") == nil &&
		w.attribute(n, model.SwiftUIEntry) == nil
}

func (w *walker) walkCallable(n *sitter.Node, s scope, name string) error {
	kind := model.KindFunction
	if s.typ != "" {
		kind = model.KindMethod
	}
	if err := w.symbol(n, s, name, kind); err != nil {
		return err
	}
	return w.walkBody(n, caller{src: s.qualify(name), scope: s, locals: w.withParameters(n, nil)})
}

// symbol emits one declaration, or nothing for broken code with no name.
func (w *walker) symbol(n *sitter.Node, s scope, name string, kind model.SymbolKind) error {
	if name == "" {
		return nil
	}
	receiver := ""
	switch {
	case isRequirement(n):
		receiver = extract.ReceiverRequirement
	case w.types.asked[s.qualify(name)]:
		receiver = extract.ReceiverDefault
	}
	return w.emit.Symbol(extract.EmittedSymbol{
		Receiver:        receiver,
		Name:            name[strings.LastIndex(name, ".")+1:],
		Qualified:       s.qualify(name),
		Kind:            kind,
		Visibility:      w.visibility(n, s.visibility),
		ParentQualified: s.typ,
		LineStart:       declLine(n),
		LineEnd:         extract.Line(n.EndPosition()),
	})
}

// isRequirement reports whether n is a member a protocol asks for.
func isRequirement(n *sitter.Node) bool {
	return n.Kind() == "protocol_function_declaration" || n.Kind() == "protocol_property_declaration"
}

// declLine is the line that names a declaration, below any attributes
// stacked on it.
func declLine(n *sitter.Node) int {
	if mods := childOfKind(n, "modifiers"); mods != nil {
		if next := mods.NextSibling(); next != nil {
			return extract.Line(next.StartPosition())
		}
	}
	return extract.Line(n.StartPosition())
}

// edge emits one edge at n's line, or nothing when it has no target.
func (w *walker) edge(n *sitter.Node, src, target string, kind model.EdgeKind, conf float64) error {
	return w.send(n, extract.EmittedEdge{SourceQualified: src, TargetQualified: target, Kind: kind, Confidence: conf})
}

func (w *walker) send(n *sitter.Node, e extract.EmittedEdge) error {
	if e.TargetQualified == "" && e.FieldChain == "" {
		return nil
	}
	line := extract.Line(n.StartPosition())
	e.Line = &line
	return w.emit.Edge(e)
}

// visibility reads a declaration's access level. fileprivate is reported as
// private, both being invisible outside the file, and open as public. With
// none written it is inherited, else Swift's default, internal.
// `private(set)` limits only the setter and is skipped.
func (w *walker) visibility(n *sitter.Node, inherited string) string {
	if mods := childOfKind(n, "modifiers"); mods != nil {
		for i := uint(0); i < mods.NamedChildCount(); i++ {
			m := mods.NamedChild(i)
			if m.Kind() != "visibility_modifier" {
				continue
			}
			switch w.text(m) {
			case "private", "fileprivate":
				return "private"
			case "public", "open":
				return "public"
			case "internal", "package":
				return "internal"
			}
		}
	}
	if inherited != "" {
		return inherited
	}
	return "internal"
}

// typeName reduces a written type to the name the resolver binds, generic
// arguments dropped (`Store<Order>.Page` is Store.Page). A type with no name
// of its own (`[Order]`, a function type) is "".
func (w *walker) typeName(n *sitter.Node) string {
	if n == nil {
		return ""
	}
	switch n.Kind() {
	case "type_identifier":
		return w.generics.typeOf(w.name(n))
	case "user_type":
		var parts []string
		for i := uint(0); i < n.NamedChildCount(); i++ {
			if c := n.NamedChild(i); c.Kind() == "type_identifier" {
				parts = append(parts, w.name(c))
			}
		}
		if len(parts) == 1 {
			return w.generics.typeOf(parts[0])
		}
		return strings.Join(parts, ".")
	}
	return ""
}

func (w *walker) text(n *sitter.Node) string {
	if n == nil {
		return ""
	}
	return strings.TrimSpace(extract.Text(n, w.source))
}

// name reads an identifier without the backticks that let it be a keyword,
// or the $ that takes the binding of a property (`$model`). A closure's
// `$0` keeps its own.
func (w *walker) name(n *sitter.Node) string {
	name := strings.Trim(w.text(n), "`")
	if len(name) > 1 && name[0] == '$' && !isPositional(name) {
		return name[1:]
	}
	return name
}

// isPositional reports whether name is a closure's unnamed argument, `$0`.
func isPositional(name string) bool {
	return len(name) > 1 && name[0] == '$' && name[1] >= '0' && name[1] <= '9'
}

// childOfKind returns n's first child of a kind, or nil, also for a nil n.
func childOfKind(n *sitter.Node, kind string) *sitter.Node {
	if n == nil {
		return nil
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if c := n.NamedChild(i); c.Kind() == kind {
			return c
		}
	}
	return nil
}
