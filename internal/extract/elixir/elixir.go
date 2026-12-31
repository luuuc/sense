// Package elixir extracts symbols and edges from Elixir source.
//
// A module, a protocol and an implementation of one are symbols, and so is a
// function: one for all its clauses and arities, as a call does not say which
// it means. `def`, `alias` and `use` parse as ordinary calls, so a fixed list
// of them is read by name and no macro is expanded.
//
// A call goes out as it is written, with the aliases of its file put in full.
// What a bare name, a module picked in config or a template stands for depends
// on other files: each file says what its modules alias, import and own
// (extract.ElixirFile) and the resolver puts the two together
// (resolve/elixir.go).
package elixir

import (
	"path"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/grammars"
	"github.com/luuuc/sense/internal/model"
)

// Extractor implements extract.Extractor for Elixir.
type Extractor struct{}

// Grammar returns the tree-sitter Elixir grammar.
func (Extractor) Grammar() *sitter.Language { return grammars.Elixir() }

// Language returns the language key this extractor extracts.
func (Extractor) Language() string { return "elixir" }

// Extensions returns the file extensions this extractor claims.
func (Extractor) Extensions() []string { return []string{".ex", ".exs"} }

// Tier reports Elixir's current support tier.
func (Extractor) Tier() extract.Tier { return extract.TierStandard }

// Extract walks one parsed Elixir file.
func (Extractor) Extract(tree *sitter.Tree, source []byte, filePath string, emit extract.Emitter) error {
	if tree == nil {
		return nil
	}
	w := newWalker(source, filePath)
	w.declare(tree.RootNode(), nil)
	w.scanBodies()
	if isConfigFile(filePath) {
		w.readConfig(tree.RootNode())
	}
	return w.flush(emit)
}

func init() { extract.Register(Extractor{}) }

// walker reads a file in two passes: what it declares, then what each body
// calls, as a call may come before the alias or the function it goes through.
type walker struct {
	source []byte
	path   string
	// symbols are kept until the end: a later clause moves a function's last line.
	symbols []extract.EmittedSymbol
	index   map[string]int
	edges   []extract.EmittedEdge
	modules []*module
	bodies  []body
	config  []extract.ElixirConfig
	// named are the strings a render already read as the file of another view.
	named map[uintptr]bool
	// base and lineStarts are set for a template: where it starts in its file,
	// and where each line of that file does (template.go).
	base       int
	lineStarts []int
}

func newWalker(source []byte, file string) *walker {
	return &walker{source: source, path: file, index: map[string]int{}, named: map[uintptr]bool{}}
}

type module struct {
	extract.ElixirModule
	// attrs and funcs are what `@repo` and `repo()` stand for.
	attrs, funcs map[string]value
	// protocol marks a defprotocol: its functions are asked of each
	// implementation.
	protocol bool
	// view is the module a controller renders with, when `put_view` says so.
	view string
}

// body is code that calls from source. skip is the head of a definition: its
// own name is no call.
type body struct {
	node   *sitter.Node
	source string
	mod    *module
	skip   uintptr
	// view is the module `put_view` names in this body.
	view string
}

// definitions are the calls that define a function, and whether it is private.
var definitions = map[string]bool{
	"def": false, "defp": true, "defmacro": false, "defmacrop": true,
	"defguard": false, "defguardp": true, "defdelegate": false,
}

// directives name modules and call nothing.
var directives = map[string]bool{"alias": true, "import": true, "require": true, "use": true}

// declare reads the declarations among the children of n, in mod.
func (w *walker) declare(n *sitter.Node, mod *module) {
	for _, c := range namedChildren(n) {
		switch c.Kind() {
		case "call":
			w.declareCall(c, mod)
		case "unary_operator":
			w.attribute(c, mod)
		default:
			w.body(c, mod)
		}
	}
}

func (w *walker) declareCall(c *sitter.Node, mod *module) {
	name := w.calledName(c)
	_, defines := definitions[name]
	switch {
	case name == "defmodule" || name == "defprotocol":
		w.declareModule(c, mod, name)
	case name == "defimpl":
		w.declareImpl(c, mod)
	case mod == nil:
		// code outside any module calls from nowhere
	case defines:
		w.declareFunction(c, mod, name)
	case directives[name]:
		w.directive(c, mod, name)
	default:
		w.statement(c, mod, name)
	}
}

// statement reads any other call in a module: `if`, `describe`, `schema`. What
// its block defines is the module's, and the rest calls from the module.
func (w *walker) statement(c *sitter.Node, mod *module, name string) {
	if name == "embed_templates" {
		if pattern := w.stringOf(firstArgument(c)); pattern != "" {
			mod.Templates = append(mod.Templates, path.Join(path.Dir(w.path), path.Dir(pattern)))
		}
	}
	block := firstOf(c, "do_block")
	if block == nil || name == "quote" {
		w.body(c, mod)
		return
	}
	w.body(firstOf(c, "arguments"), mod)
	w.declare(block, mod)
}

func (w *walker) body(n *sitter.Node, mod *module) {
	if n != nil && mod != nil {
		w.bodies = append(w.bodies, body{node: n, source: mod.Name, mod: mod})
	}
}

func (w *walker) declareModule(c *sitter.Node, parent *module, keyword string) {
	name := w.text(firstArgument(c))
	if name == "" {
		return
	}
	kind := model.KindModule
	if keyword == "defprotocol" {
		kind = model.KindInterface
	}
	if parent != nil {
		first, _, _ := strings.Cut(name, ".")
		parent.Aliases[first] = parent.Name + "." + first
		name = parent.Name + "." + name
	}
	m := w.addModule(c, parent, name, kind)
	m.protocol = keyword == "defprotocol"
	m.Templates = append(m.Templates, viewTemplates(w.path, name)...)
	w.declare(firstOf(c, "do_block"), m)
}

// declareImpl reads `defimpl Proto, for: Type`: a module named Proto.Type. With
// several types the same code is one module each, and with none it is for the
// module around it.
func (w *walker) declareImpl(c *sitter.Node, parent *module) {
	args := firstOf(c, "arguments")
	scope := newModule("")
	if parent != nil {
		scope = parent
	}
	proto := scope.Expand(w.text(firstOf(args, "alias")))
	if proto == "" {
		return
	}
	var types []string
	if v := w.keyword(args, "for"); v != nil {
		for _, a := range aliasesIn(v) {
			types = append(types, scope.Expand(w.text(a)))
		}
	} else if parent != nil {
		types = []string{parent.Name}
	}
	for _, t := range types {
		m := w.addModule(c, parent, proto+"."+t, model.KindModule)
		m.Implements = append(m.Implements, proto)
		w.edge(c, m.Name, proto, model.EdgeInherits)
		w.declare(firstOf(c, "do_block"), m)
	}
}

// addModule adds a module that reads names the way the one around it does.
func (w *walker) addModule(c *sitter.Node, parent *module, name string, kind model.SymbolKind) *module {
	m := newModule(name)
	owner := ""
	if parent != nil {
		owner = parent.Name
		for k, v := range parent.Aliases {
			m.Aliases[k] = v
		}
		m.Imports = append(m.Imports, parent.Imports...)
	}
	w.modules = append(w.modules, m)
	w.symbol(c, name, owner, kind, "public", "")
	return m
}

func newModule(name string) *module {
	m := &module{attrs: map[string]value{}, funcs: map[string]value{}}
	m.Name, m.Aliases = name, map[string]string{}
	return m
}

// declareFunction reads one clause of a function. All clauses are one symbol.
func (w *walker) declareFunction(c *sitter.Node, mod *module, keyword string) {
	head := firstArgument(c)
	if head != nil && head.Kind() == "binary_operator" && w.text(head.ChildByFieldName("operator")) == "when" {
		head = head.ChildByFieldName("left")
	}
	name, params := "", 0
	switch {
	case head == nil:
	case head.Kind() == "identifier":
		name = w.text(head)
	case head.Kind() == "call":
		name = w.calledName(head)
		params = len(namedChildren(firstOf(head, "arguments")))
	}
	if name == "" {
		w.body(c, mod) // a name made at compile time: `def unquote(name)()`
		return
	}
	visibility := "public"
	if definitions[keyword] {
		visibility = "private"
	}
	qualified := mod.Name + "." + name
	if mod.protocol {
		w.requirement(c, name, mod)
		return
	}
	w.symbol(c, name, mod.Name, model.KindFunction, visibility, "")
	if keyword == "defdelegate" {
		w.delegate(c, mod, qualified, name)
		return
	}
	if params == 0 {
		if v := w.valueOf(w.onlyExpression(c), mod); v != (value{}) {
			mod.funcs[name] = v
		}
	}
	w.bodies = append(w.bodies, body{node: c, source: qualified, mod: mod, skip: head.Id()})
}

// delegate links `defdelegate all(x), to: Repo, as: :list` to Repo.list.
func (w *walker) delegate(c *sitter.Node, mod *module, qualified, name string) {
	args := firstOf(c, "arguments")
	to := w.valueOf(w.keyword(args, "to"), mod).module
	if to == "" {
		return
	}
	if as := w.atom(w.keyword(args, "as")); as != "" {
		name = as
	}
	w.edge(c, qualified, to+"."+name, model.EdgeCalls)
}

// directive reads alias, import, require and use. Inside a `quote` they are
// for the module that will use the macro, and are left out.
func (w *walker) directive(c *sitter.Node, mod *module, name string) {
	args := firstOf(c, "arguments")
	first := firstArgument(c)
	for _, written := range w.moduleNames(first) {
		full := mod.Expand(written)
		switch name {
		case "alias":
			short := full[strings.LastIndex(full, ".")+1:]
			if as := w.keyword(args, "as"); as != nil && first.Kind() == "alias" {
				short = w.text(as)
			}
			mod.Aliases[short] = full
		case "import":
			mod.Imports = append(mod.Imports, full)
			w.edge(c, mod.Name, full, model.EdgeImports)
		case "use":
			w.edge(c, mod.Name, full+".__using__", model.EdgeCalls)
		}
	}
	w.body(firstOf(args, "keywords"), mod)
}

// moduleNames returns the modules a directive names: `A.B`, `__MODULE__`, or
// `A.{B, C}` for two.
func (w *walker) moduleNames(n *sitter.Node) []string {
	if n == nil {
		return nil
	}
	switch n.Kind() {
	case "alias":
		return []string{w.text(n)}
	case "identifier":
		if w.text(n) == "__MODULE__" {
			return []string{"__MODULE__"}
		}
	case "dot":
		left := w.moduleNames(n.ChildByFieldName("left"))
		right := n.ChildByFieldName("right")
		if len(left) != 1 || right == nil {
			return nil
		}
		var out []string
		for _, a := range aliasesIn(right) {
			out = append(out, left[0]+"."+w.text(a))
		}
		return out
	}
	return nil
}

// attribute reads `@name value` in a module.
func (w *walker) attribute(n *sitter.Node, mod *module) {
	set := n.ChildByFieldName("operand")
	if mod == nil || w.text(n.ChildByFieldName("operator")) != "@" || set == nil || set.Kind() != "call" {
		w.body(n, mod)
		return
	}
	name, arg := w.calledName(set), firstArgument(set)
	switch name {
	case "behaviour":
		if b := mod.Expand(w.text(arg)); b != "" {
			mod.Implements = append(mod.Implements, b)
			w.edge(n, mod.Name, b, model.EdgeInherits)
		}
	case "callback", "macrocallback":
		w.callback(n, arg, mod)
	case "doc", "moduledoc", "typedoc", "spec", "type", "typep", "opaque", "impl":
		// types and text call nothing
	default:
		if v := w.valueOf(arg, mod); v != (value{}) {
			mod.attrs[name] = v
		}
		w.body(arg, mod)
	}
}

// callback reads `@callback all(keyword) :: [t]`: a function the behaviour asks
// for and does not have.
func (w *walker) callback(at, spec *sitter.Node, mod *module) {
	for spec != nil && spec.Kind() == "binary_operator" {
		spec = spec.ChildByFieldName("left")
	}
	if spec != nil && spec.Kind() == "call" {
		if name := w.calledName(spec); name != "" {
			w.requirement(at, name, mod)
		}
	}
}

// requirement adds a function a protocol or a behaviour asks for. It runs
// that of whichever module implements it.
func (w *walker) requirement(n *sitter.Node, name string, mod *module) {
	w.symbol(n, name, mod.Name, model.KindFunction, "public", extract.ReceiverRequirement)
	w.edge(n, mod.Name+"."+name, extract.PrefixElixirImpl+mod.Name+"#"+name, model.EdgeCalls)
}

// symbol adds a symbol, or stretches the one of that name over n.
func (w *walker) symbol(n *sitter.Node, name, owner string, kind model.SymbolKind, visibility, receiver string) {
	qualified := name
	if kind == model.KindFunction {
		qualified = owner + "." + name
	}
	start, end := extract.Line(n.StartPosition()), extract.Line(n.EndPosition())
	if i, ok := w.index[qualified]; ok {
		s := &w.symbols[i]
		s.LineStart, s.LineEnd = min(s.LineStart, start), max(s.LineEnd, end)
		if receiver == "" {
			s.Receiver = ""
		}
		return
	}
	w.index[qualified] = len(w.symbols)
	short := name[strings.LastIndex(name, ".")+1:]
	w.symbols = append(w.symbols, extract.EmittedSymbol{
		Name: short, Qualified: qualified, Kind: kind, Visibility: visibility, Receiver: receiver,
		ParentQualified: owner, LineStart: start, LineEnd: end,
	})
}

func (w *walker) edge(n *sitter.Node, source, target string, kind model.EdgeKind) {
	line := extract.Line(n.StartPosition())
	if w.lineStarts != nil {
		line = w.lineOf(int(n.StartByte()))
	}
	w.edgeOn(line, source, target, kind)
}

// edgeAt emits an edge at a byte of a template.
func (w *walker) edgeAt(at int, source, target string, kind model.EdgeKind) {
	w.edgeOn(w.lineOf(at), source, target, kind)
}

func (w *walker) edgeOn(line int, source, target string, kind model.EdgeKind) {
	w.edges = append(w.edges, extract.EmittedEdge{
		SourceQualified: source, TargetQualified: target, Kind: kind, Line: &line, Confidence: extract.ConfidenceStatic,
	})
}

// flush emits what the file holds: symbols, edges, then what the resolver
// reads its names with.
func (w *walker) flush(emit extract.Emitter) error {
	for _, s := range w.symbols {
		if err := emit.Symbol(s); err != nil {
			return err
		}
	}
	for _, e := range w.edges {
		if err := emit.Edge(e); err != nil {
			return err
		}
	}
	he, ok := emit.(extract.ElixirHarvestEmitter)
	if !ok || len(w.modules)+len(w.config) == 0 {
		return nil
	}
	file := extract.ElixirFile{Config: w.config}
	for _, m := range w.modules {
		file.Modules = append(file.Modules, m.ElixirModule)
	}
	return he.ElixirFile(file)
}

// viewTemplates returns the folder of the templates of a Phoenix view. Phoenix
// names it after the module, without the first word: ShopWeb.Admin.OrderView,
// in a file under `views`, owns `templates/admin/order` beside that folder.
func viewTemplates(file, module string) []string {
	i := strings.LastIndex(file, "/views/")
	words := strings.Split(strings.TrimSuffix(module, "View"), ".")
	if i < 0 || !strings.HasSuffix(module, "View") || len(words) < 2 {
		return nil
	}
	dir := file[:i] + "/templates"
	for _, word := range words[1:] {
		dir += "/" + underscore(word)
	}
	return []string{dir}
}

// underscore writes a module word the way Elixir names its file: OrderLine is
// order_line, CMSPage is cms_page.
func underscore(word string) string {
	var b strings.Builder
	for i, c := range word {
		upper := c >= 'A' && c <= 'Z'
		if upper && i > 0 {
			before, after := word[i-1], byte(0)
			if i+1 < len(word) {
				after = word[i+1]
			}
			if isLower(before) || (after != 0 && isLower(after) && before != '_') {
				b.WriteByte('_')
			}
		}
		b.WriteRune(c)
	}
	return strings.ToLower(b.String())
}

func isLower(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }

func (w *walker) text(n *sitter.Node) string {
	if n == nil {
		return ""
	}
	return extract.Text(n, w.source)
}

// calledName returns the name a call is made by, "" when it is not a bare one.
func (w *walker) calledName(c *sitter.Node) string {
	if t := c.ChildByFieldName("target"); t != nil && t.Kind() == "identifier" {
		return w.text(t)
	}
	return ""
}

// keyword returns the value of `name:` among the arguments of a call, or nil.
func (w *walker) keyword(args *sitter.Node, name string) *sitter.Node {
	for _, p := range namedChildren(firstOf(args, "keywords")) {
		if keywordName(w.text(p.ChildByFieldName("key"))) == name {
			return p.ChildByFieldName("value")
		}
	}
	return nil
}

// keywordName returns the name of a key written `name: ` or `"name": `.
func keywordName(key string) string {
	return strings.Trim(strings.TrimSuffix(strings.TrimSpace(key), ":"), `"`)
}

// atom returns the name of `:name`, "" for any other node.
func (w *walker) atom(n *sitter.Node) string {
	if n == nil || (n.Kind() != "atom" && n.Kind() != "quoted_atom") {
		return ""
	}
	return strings.Trim(strings.TrimPrefix(w.text(n), ":"), `"`)
}

// stringOf returns the text of a string with nothing worked out inside it, ""
// for any other node.
func (w *walker) stringOf(n *sitter.Node) string {
	if n == nil || n.Kind() != "string" || firstOf(n, "interpolation") != nil {
		return ""
	}
	return w.text(firstOf(n, "quoted_content"))
}

// onlyExpression returns what a definition comes down to when its body is one
// expression, written `do: x` or in a block.
func (w *walker) onlyExpression(def *sitter.Node) *sitter.Node {
	if v := w.keyword(firstOf(def, "arguments"), "do"); v != nil {
		return v
	}
	if block := namedChildren(firstOf(def, "do_block")); len(block) == 1 {
		return block[0]
	}
	return nil
}

func firstArgument(c *sitter.Node) *sitter.Node {
	if args := namedChildren(firstOf(c, "arguments")); len(args) > 0 {
		return args[0]
	}
	return nil
}

// aliasesIn returns n when it is a module name, or the ones a list or tuple
// holds.
func aliasesIn(n *sitter.Node) []*sitter.Node {
	if n.Kind() == "alias" {
		return []*sitter.Node{n}
	}
	var out []*sitter.Node
	for _, c := range namedChildren(n) {
		if c.Kind() == "alias" {
			out = append(out, c)
		}
	}
	return out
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
