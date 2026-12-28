// Package dart extracts symbols and edges from Dart source.
//
// A class, mixin, enum, extension type and typedef are symbols, and so are
// functions, methods, getters and the variables of a file. A field is what its
// class holds and no symbol. An extension is not one either: it adds members
// to the type it names, which may live in another file. Code that runs outside
// any method (a field's initializer, an unnamed constructor) calls from the
// class.
//
// Dart leaves most types unwritten, and the ones that matter to a call are
// declared in other files. So a call goes out with the way to its receiver as
// a chain (code.go), and each file with what it declares, imports and exports
// (extract.DartFile). The resolver puts the two together (resolve/dart.go).
package dart

import (
	"slices"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/grammars"
	"github.com/luuuc/sense/internal/model"
)

// Extractor implements extract.Extractor for Dart.
type Extractor struct{}

// Grammar returns the tree-sitter Dart grammar.
func (Extractor) Grammar() *sitter.Language { return grammars.Dart() }

// Language returns the language key this extractor extracts.
func (Extractor) Language() string { return "dart" }

// Extensions returns the file extensions this extractor claims.
func (Extractor) Extensions() []string { return []string{".dart"} }

// Tier reports Dart's current support tier.
func (Extractor) Tier() extract.Tier { return extract.TierStandard }

// Extract walks one parsed Dart file.
func (Extractor) Extract(tree *sitter.Tree, source []byte, _ string, emit extract.Emitter) error {
	if tree == nil {
		return nil
	}
	w := &walker{
		source: source, emit: emit, prefixes: map[string]bool{}, seen: map[string]bool{},
		file: extract.DartFile{Vars: map[string]string{}},
	}
	if err := w.walkFile(tree.RootNode()); err != nil {
		return err
	}
	return w.harvest(tree.RootNode())
}

func init() { extract.Register(Extractor{}) }

type walker struct {
	source []byte
	emit   extract.Emitter
	// prefixes are the names imports are read under: `import 'order.dart' as o`.
	prefixes map[string]bool
	// seen holds the symbols emitted: a getter and its setter are one.
	seen map[string]bool
	file extract.DartFile
}

// class is the type whose members are being read. An extension has no symbol,
// so nothing belongs to it but what its methods run.
type class struct {
	extract.DartType
	isExtension bool
	// widget is what a Flutter state belongs to, "" for any other class.
	widget string
}

// walkFile reads the declarations of a file. The grammar lays the parts of one
// side by side, `@override`, `int`, `total = 3`, so what is read so far is kept
// until the node that ends it.
func (w *walker) walkFile(root *sitter.Node) error {
	var before []*sitter.Node
	for i := uint(0); i < root.NamedChildCount(); i++ {
		n := root.NamedChild(i)
		var err error
		switch n.Kind() {
		case "import_or_export", "part_directive", "part_of_directive":
			w.readDirective(n)
		case "class_definition", "mixin_declaration", "enum_declaration", "extension_type_declaration":
			err = w.walkType(n)
		case "extension_declaration":
			err = w.walkExtension(n)
		case "type_alias":
			err = w.walkAlias(n)
		case "function_signature", "getter_signature", "setter_signature":
			err = w.walkMember(n, n, bodyAfter(root, i), nil)
		case "static_final_declaration_list", "initialized_identifier_list":
			err = w.walkVariables(n, w.types(before))
		default:
			before = append(before, n)
			continue
		}
		if err != nil {
			return err
		}
		before = nil
	}
	return nil
}

// readDirective records what the file imports, exports and is a part of.
func (w *walker) readDirective(n *sitter.Node) {
	uri := w.uri(n)
	switch n.Kind() {
	case "part_directive":
		w.file.Parts = append(w.file.Parts, uri)
	case "part_of_directive":
		w.file.PartOf = uri
	default:
		if firstOf(n, "library_export") != nil {
			w.file.Exports = append(w.file.Exports, uri)
			return
		}
		if as := firstOf(firstOf(firstOf(n, "library_import"), "import_specification"), "identifier"); as != nil {
			w.prefixes[w.text(as)] = true
			uri += importedAs + w.text(as)
		}
		w.file.Imports = append(w.file.Imports, uri)
	}
}

// uri reads the file a directive names, "" when it names a library instead.
func (w *walker) uri(n *sitter.Node) string {
	uri := ""
	_ = extract.WalkNamedDescendants(n, "uri", func(u *sitter.Node) error {
		if uri == "" {
			uri = strings.Trim(w.text(u), `'"`)
		}
		return nil
	})
	return uri
}

// walkType emits a type, what it is made from, and its members.
func (w *walker) walkType(n *sitter.Node) error {
	name, made := declaredName(n), n
	if alias := firstOf(n, "mixin_application_class"); alias != nil { // `class A = B with C;`
		name, made = firstOf(alias, "identifier"), firstOf(alias, "mixin_application")
	}
	cl := &class{DartType: extract.DartType{
		Name: w.text(name), Params: w.typeParameters(firstOf(n, "type_parameters")), Members: map[string]string{},
	}}
	kind := model.KindClass
	if n.Kind() == "enum_declaration" {
		kind = model.KindType
	}
	if err := w.symbol(n, n, cl.Name, "", kind); err != nil {
		return err
	}
	cl.Supers, cl.Interfaces = w.supers(made)
	for _, base := range slices.Concat(cl.Supers, cl.Interfaces) {
		if err := w.edge(n, extract.EmittedEdge{SourceQualified: cl.Name, TargetQualified: typeName(base), Kind: model.EdgeInherits}); err != nil {
			return err
		}
	}
	if rep := n.ChildByFieldName("representation"); rep != nil {
		cl.Members[w.text(rep.ChildByFieldName("name"))] = typed(firstType(w.types(namedChildren(rep))))
	}
	w.joinWidget(cl)
	if err := w.walkMembers(n.ChildByFieldName("body"), firstOf(n, "class_body"), cl); err != nil {
		return err
	}
	if err := w.runInherited(n, cl); err != nil {
		return err
	}
	w.file.Types = append(w.file.Types, cl.DartType)
	return nil
}

// walkAlias emits `typedef Orders = List<Order>`.
func (w *walker) walkAlias(n *sitter.Node) error {
	types := w.types(namedChildren(n))
	if len(types) < 2 {
		return w.symbol(n, n, firstType(types), "", model.KindType)
	}
	name, target := types[0], types[1]
	if firstOf(n, "formal_parameter_list") != nil { // the old `typedef Order Make(int id);`
		name, target = types[1], "Function<"+types[0]+">"
	}
	w.file.Types = append(w.file.Types, extract.DartType{
		Name: name, Alias: target, Params: w.typeParameters(firstOf(n, "type_parameters")),
	})
	return w.symbol(n, n, name, "", model.KindType)
}

// supers lists the types n is made from, the one whose members win first: the
// last mixin, then the superclass. interfaces are those it only has the shape
// of, a mixin's `on` among them: the class it is mixed into brings the code.
func (w *walker) supers(n *sitter.Node) (supers, interfaces []string) {
	super := firstOf(n, "superclass")
	mixins := firstOf(n, "mixins")
	if mixins == nil {
		mixins = firstOf(super, "mixins")
	}
	supers = w.types(namedChildren(mixins))
	slices.Reverse(supers)
	supers = append(supers, w.types(namedChildren(super))...)
	switch n.Kind() {
	case "mixin_application":
		supers = append(supers, w.types(namedChildren(n))...)
	case "mixin_declaration":
		interfaces = w.types(namedChildren(n))
	}
	interfaces = append(interfaces, w.types(namedChildren(firstOf(n, "interfaces")))...)
	return dropEmpty(supers), dropEmpty(interfaces)
}

// joinWidget types the `widget` a Flutter state reads its widget through:
// `class _CartState extends State<Cart>`.
func (w *walker) joinWidget(cl *class) {
	for _, base := range cl.Supers {
		name, args := SplitType(base)
		if strings.HasSuffix(name, "State") && len(args) == 1 {
			cl.Members["widget"] = typed(args[0])
			if !cl.hasParam(args[0]) { // `State<W>` names no widget
				cl.widget = typeName(args[0])
			}
			return
		}
	}
}

// hasParam reports whether name is one of the class's type parameters.
func (cl *class) hasParam(name string) bool {
	return slices.ContainsFunc(cl.Params, func(p string) bool {
		p, _, _ = strings.Cut(p, ":")
		return p == name
	})
}

// walkExtension reads the members an extension adds under the type it is on.
func (w *walker) walkExtension(n *sitter.Node) error {
	on := firstType(w.types(namedChildren(n)))
	if on == "" {
		return nil
	}
	cl := &class{isExtension: true, DartType: extract.DartType{
		Name: typeName(on), Extension: true, Params: w.typeParameters(firstOf(n, "type_parameters")), Members: map[string]string{},
	}}
	if err := w.walkMembers(n.ChildByFieldName("body"), nil, cl); err != nil {
		return err
	}
	w.file.Types = append(w.file.Types, cl.DartType)
	return nil
}

func (w *walker) walkMembers(body, orBody *sitter.Node, cl *class) error {
	if body == nil {
		body = orBody
	}
	if body == nil {
		return nil
	}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		n := body.NamedChild(i)
		var err error
		switch n.Kind() {
		case "method_signature":
			if err = w.walkMember(n, signature(n), bodyAfter(body, i), cl); err == nil && w.overrides(body, i) {
				err = w.runByFlutter(n, signature(n), cl)
			}
		case "declaration":
			if sig := signature(n); sig != nil {
				err = w.walkMember(n, sig, nil, cl)
			} else {
				err = w.walkFields(n, cl)
			}
		case "enum_constant":
			_, err = w.sequence(n, after(n, n.ChildByFieldName("name")), code{src: cl.Name, locals: locals{}})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// signature returns the node that says what a member is, or nil for a field.
func signature(n *sitter.Node) *sitter.Node {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if c := n.NamedChild(i); strings.HasSuffix(c.Kind(), "_signature") {
			return c
		}
	}
	return nil
}

// bodyAfter returns the function body that follows child i of n, or nil.
func bodyAfter(n *sitter.Node, i uint) *sitter.Node {
	if next := n.NamedChild(i + 1); next != nil && next.Kind() == "function_body" {
		return next
	}
	return nil
}

// walkMember emits a function, getter or named constructor and what it runs.
// cl is nil at the top of a file.
func (w *walker) walkMember(decl, sig, body *sitter.Node, cl *class) error {
	name, kind, src, isConstructor := w.memberName(sig), model.KindFunction, "", strings.Contains(sig.Kind(), "constructor")
	end := decl
	if body != nil {
		end = body
	}
	returns := typed(firstType(w.types(namedChildren(sig))))
	owner := ""
	switch {
	case cl == nil:
		w.file.Vars[name] = returns
	case name != "":
		// A static method and a constructor are functions: a child's own of the
		// same name replaces neither.
		owner = cl.Name
		if isConstructor {
			returns = typed(cl.Name)
		} else if !hasToken(decl, "static") {
			kind = model.KindMethod
		}
		if sig.Kind() != "setter_signature" || cl.Members[name] == "" {
			cl.Members[name] = returns
		}
	case !cl.isExtension:
		src = cl.Name // an operator, or the unnamed constructor
	}
	if name != "" {
		src = qualify(owner, name)
		if err := w.symbol(decl, end, name, owner, kind); err != nil {
			return err
		}
	}
	return w.walkCode(decl, sig, body, src)
}

// walkCode reads what the member src runs: the default values of its
// parameters, what a constructor hands over to, and its body.
func (w *walker) walkCode(decl, sig, body *sitter.Node, src string) error {
	c := code{src: src, locals: w.parameters(sig, nil)}
	if err := w.defaults(sig, c); err != nil {
		return err
	}
	if sig.Kind() == "redirecting_factory_constructor_signature" {
		return w.redirect(sig, c)
	}
	for _, inits := range []*sitter.Node{firstOf(decl, "initializers"), firstOf(decl, "redirection")} {
		if inits == nil {
			continue
		}
		if _, err := w.head(inits, c); err != nil {
			return err
		}
	}
	if body == nil {
		return nil
	}
	_, err := w.sequence(body, 0, c)
	return err
}

// redirect reads the constructor a factory hands over to: `factory Order.of(int
// id) = _Order.of;`.
func (w *walker) redirect(sig *sitter.Node, c code) error {
	var to []string
	for _, n := range namedChildren(sig)[after(sig, firstOf(sig, "formal_parameter_list")):] {
		if n.Kind() != "type_arguments" {
			to = append(to, w.text(n))
		}
	}
	if len(to) > 1 && w.prefixes[to[0]] {
		to = append([]string{to[0] + "." + to[1]}, to[2:]...)
	}
	v := value{named: to[0], at: sig}
	if len(to) > 1 {
		v = value{named: to[1], receiver: typed(to[0]), member: true, at: sig}
	}
	return w.call(v, c)
}

// memberName reads the name a signature declares: "" for an operator and for
// the constructor named only by its class.
func (w *walker) memberName(sig *sitter.Node) string {
	if sig.Kind() == "operator_signature" {
		return ""
	}
	var names []string
	for i := uint(0); i < sig.NamedChildCount(); i++ {
		if c := sig.NamedChild(i); c.Kind() == "identifier" {
			names = append(names, w.text(c))
		}
	}
	if len(names) == 0 || strings.Contains(sig.Kind(), "constructor") && len(names) == 1 {
		return ""
	}
	return names[len(names)-1]
}

// walkFields records the type of each field a declaration names, and emits
// what the class holds by it and what its initializer runs.
func (w *walker) walkFields(n *sitter.Node, cl *class) error {
	written := firstType(w.types(namedChildren(n)))
	return w.eachVariable(n, func(v *sitter.Node, name string) error {
		if cl.isExtension {
			return nil
		}
		value, err := w.sequence(v, 1, code{src: cl.Name, locals: locals{}})
		if err != nil {
			return err
		}
		held := typeNames(written)
		if written != "" {
			value = typed(written)
		} else if value != "" && !strings.Contains(value, chainStep) && startsUpper(value) {
			held = []string{value} // `final cart = Cart();`
		}
		cl.Members[name] = value
		for _, h := range held {
			if h == cl.Name {
				continue
			}
			if err := w.edge(v, extract.EmittedEdge{SourceQualified: cl.Name, TargetQualified: h, Kind: model.EdgeComposes}); err != nil {
				return err
			}
		}
		return nil
	})
}

// walkVariables emits the variables declared at the top of a file.
func (w *walker) walkVariables(n *sitter.Node, types []string) error {
	return w.eachVariable(n, func(v *sitter.Node, name string) error {
		if err := w.symbol(v, v, name, "", model.KindConstant); err != nil {
			return err
		}
		value, err := w.sequence(v, 1, code{src: name, locals: locals{}})
		if written := firstType(types); written != "" {
			value = typed(written)
		}
		w.file.Vars[name] = value
		return err
	})
}

// eachVariable visits each `name = value` under n with its name.
func (w *walker) eachVariable(n *sitter.Node, visit func(*sitter.Node, string) error) error {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		c := n.NamedChild(i)
		var err error
		switch c.Kind() {
		case "static_final_declaration_list", "initialized_identifier_list", "identifier_list":
			err = w.eachVariable(c, visit)
		case "static_final_declaration", "initialized_identifier":
			err = visit(c, w.text(firstOf(c, "identifier")))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// symbol emits one declaration, once, or nothing for broken code with no name.
func (w *walker) symbol(n, end *sitter.Node, name, owner string, kind model.SymbolKind) error {
	qualified := qualify(owner, name)
	if name == "" || w.seen[qualified] {
		return nil
	}
	w.seen[qualified] = true
	visibility := "public"
	if strings.HasPrefix(name, "_") {
		visibility = "private"
	}
	return w.emit.Symbol(extract.EmittedSymbol{
		Name: name, Qualified: qualified, Kind: kind, Visibility: visibility, ParentQualified: owner,
		LineStart: extract.Line(n.StartPosition()), LineEnd: extract.Line(end.EndPosition()),
	})
}

// edge emits an edge at n's line, at static confidence unless it says another.
// Code that belongs to no symbol calls from nowhere.
func (w *walker) edge(n *sitter.Node, e extract.EmittedEdge) error {
	if e.SourceQualified == "" || e.TargetQualified == "" {
		return nil
	}
	if e.Confidence == 0 {
		e.Confidence = extract.ConfidenceStatic
	}
	line := extract.Line(n.StartPosition())
	e.Line = &line
	return w.emit.Edge(e)
}

func qualify(owner, name string) string {
	if owner == "" {
		return name
	}
	return owner + "." + name
}

func (w *walker) text(n *sitter.Node) string {
	if n == nil {
		return ""
	}
	return extract.Text(n, w.source)
}

// firstOf returns n's first child of a kind, or nil, also for a nil n.
func firstOf(n *sitter.Node, kind string) *sitter.Node {
	for _, c := range namedChildren(n) {
		if c.Kind() == kind {
			return c
		}
	}
	return nil
}

func namedChildren(n *sitter.Node) []*sitter.Node {
	if n == nil {
		return nil
	}
	out := make([]*sitter.Node, 0, n.NamedChildCount())
	for i := uint(0); i < n.NamedChildCount(); i++ {
		out = append(out, n.NamedChild(i))
	}
	return out
}

// hasToken reports whether a keyword is written directly in n.
func hasToken(n *sitter.Node, token string) bool {
	for i := uint(0); i < n.ChildCount(); i++ {
		if n.Child(i).Kind() == token {
			return true
		}
	}
	return false
}
