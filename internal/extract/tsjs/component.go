package tsjs

import (
	"path"
	"slices"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/extract/markup"
	"github.com/luuuc/sense/internal/grammars"
	"github.com/luuuc/sense/internal/model"
)

// component.go reads a file that is one component: script blocks and a
// template. The file is a symbol named after it. What the script declares is
// its member (`Card.save`), so a name every component uses for itself never
// binds elsewhere. The component calls, or references by name, whatever its
// template and the script outside its functions use.
//
// The framework's own extractor finds the scripts, the expressions and the
// component tags; nothing here knows how its template is written.

// Component is a component file as its framework's extractor read it.
type Component struct {
	Source  []byte
	Path    string
	Scripts []markup.Span
	// Expressions are the script expressions of the template.
	Expressions []Expression
	// Tags are the components the template puts on screen.
	Tags []ComponentTag
	// Dollar says that `$name` reads the value held by name.
	Dollar bool
	// Registered says that a tag the script does not name can be a component the
	// app registered under that name.
	Registered bool
}

// Expression is one script expression of a template. Handler marks one that
// runs on an event, so a bare name there is called.
type Expression struct {
	markup.Span
	Handler bool
}

// ComponentTag is one component used in a template.
type ComponentTag struct {
	Name string
	At   int
}

var componentExtensions = []string{".svelte", ".vue"}

// ComponentName names the component of a file, or returns "" for a file that is
// none.
func ComponentName(file string) string {
	ext := path.Ext(file)
	if !slices.Contains(componentExtensions, ext) {
		return ""
	}
	return strings.ReplaceAll(strings.TrimSuffix(path.Base(file), ext), ".", "_")
}

// ExtractComponent emits a component's symbols and edges.
func ExtractComponent(c Component, emit extract.Emitter) error {
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(grammars.TypeScript()); err != nil {
		return err
	}
	script := parser.Parse(c.script(), nil)
	defer script.Close()
	template := parser.Parse(c.template(), nil)
	defer template.Close()

	name := ComponentName(c.Path)
	out := &memberEmitter{Emitter: emit, component: name, members: map[string]bool{}}
	w := &walker{source: c.script(), filePath: c.Path, pkgBindings: map[string]string{}}
	root := script.RootNode()
	w.imports = w.collectImports(root)
	w.emit = importAnnotator{Emitter: out, imports: w.imports}
	nodes := extract.IndexNamed(root)
	w.collectExports(root, nodes)
	w.isModule = true
	w.collectModuleConstants(root)
	if err := emit.Symbol(extract.EmittedSymbol{
		Name: name, Qualified: name, Kind: model.KindClass, Visibility: "public",
		LineStart: 1, LineEnd: extract.Line(root.EndPosition()),
	}); err != nil {
		return err
	}
	for _, step := range []func() error{
		func() error { return w.walk(root, nil) },
		func() error { return w.walkDynamicImports(nodes) },
		func() error { return w.componentBody(root, name, c) },
		func() error { return emitHarvest(nodes, w.source, c.Path, emit) },
	} {
		if err := step(); err != nil {
			return err
		}
	}
	w.source = c.template()
	root = template.RootNode()
	if err := w.componentBody(root, name, c); err != nil {
		return err
	}
	if err := w.emitTags(c, name); err != nil {
		return err
	}
	if err := emitHarvest(extract.IndexNamed(root), w.source, c.Path, emit); err != nil {
		return err
	}
	return out.flush()
}

// script is the source with all but the script blocks blanked, so every line
// number holds.
func (c Component) script() []byte {
	out := blank(c.Source)
	for _, s := range c.Scripts {
		copy(out[s.Start:s.End], c.Source[s.Start:s.End])
	}
	return out
}

// template is the source with all but the template's expressions blanked, each
// one a statement of its own.
func (c Component) template() []byte {
	out := blank(c.Source)
	for _, e := range c.Expressions {
		copy(out[e.Start:e.End], c.Source[e.Start:e.End])
		closing := e.End
		if c.isObject(e) && string(out[e.Start-2:e.Start]) == "  " {
			copy(out[e.Start-2:], ";(")
			out[closing] = ')'
			closing++
		}
		if closing < len(out) && out[closing] == ' ' {
			out[closing] = ';'
		}
	}
	return out
}

// isObject reports an expression that would read as a block if it stood alone:
// `{ active: isActive(item) }`.
func (c Component) isObject(e Expression) bool {
	return !e.Handler && e.Start >= 2 && e.End < len(c.Source) && strings.HasPrefix(strings.TrimSpace(e.Text(c.Source)), "{")
}

func blank(src []byte) []byte {
	out := make([]byte, len(src))
	for i, c := range src {
		out[i] = ' '
		if c == '\n' {
			out[i] = c
		}
	}
	return out
}

// componentBody emits the edges of what runs with the component: every
// statement but the functions, whose bodies have edges of their own.
func (w *walker) componentBody(root *sitter.Node, name string, c Component) error {
	for i := uint(0); i < root.NamedChildCount(); i++ {
		if err := w.componentStatement(root.NamedChild(i), name, c); err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) componentStatement(n *sitter.Node, name string, c Component) error {
	owner := name
	switch n.Kind() {
	case "import_statement", "interface_declaration", "type_alias_declaration", "enum_declaration", "class_declaration":
		return nil
	case "export_statement", "lexical_declaration", "variable_declaration":
		return w.componentBody(n, name, c)
	case "function_declaration":
		owner = extract.Text(n.ChildByFieldName("name"), w.source)
	case "variable_declarator":
		if isFunctionOrClassValue(n) && isConstDeclaration(n.Parent(), w.source) { // a `let` has no symbol
			owner = extract.Text(n.ChildByFieldName("name"), w.source)
		}
		if n = n.ChildByFieldName("value"); n == nil {
			return nil
		}
	}
	if owner == name {
		if err := w.walkBodyEdges(n, name); err != nil {
			return err
		}
	}
	return w.emitNamesUsed(n, owner, c)
}

// emitNamesUsed references the functions and imports a statement names without
// calling them: `onMount(load)`, `onSave={save}`, `$user`. An event handler's
// bare name is called. A name the statement declares itself is another thing.
func (w *walker) emitNamesUsed(n *sitter.Node, owner string, c Component) error {
	declared := w.declaredIn(n)
	declared[extract.Text(n.ChildByFieldName("name"), w.source)] = true
	seen := map[string]bool{}
	return walkFrom(n, "identifier", func(id *sitter.Node) error {
		written := extract.Text(id, w.source)
		target := written
		if c.Dollar && !w.isModuleName(written) {
			target = strings.TrimPrefix(written, "$")
		}
		if !w.isModuleName(target) || declared[written] || seen[target] || isCallee(id) {
			return nil
		}
		if _, constant := w.pkgBindings[target]; constant && target == written {
			return nil // emitConstRefs has it
		}
		seen[target] = true
		kind := model.EdgeReferences
		if c.handles(id) {
			kind = model.EdgeCalls
		}
		line := extract.Line(id.StartPosition())
		return w.emit.Edge(extract.EmittedEdge{
			SourceQualified: owner, TargetQualified: target, Kind: kind, Line: &line, Confidence: extract.ConfidenceStatic,
		})
	})
}

// handles reports whether a name is all an event handler says.
func (c Component) handles(id *sitter.Node) bool {
	return slices.ContainsFunc(c.Expressions, func(e Expression) bool {
		return e.Handler && e.Start <= int(id.StartByte()) && int(id.EndByte()) <= e.End &&
			strings.TrimSpace(e.Text(c.Source)) == string(c.Source[id.StartByte():id.EndByte()])
	})
}

// declaredIn collects the parameters and variables a statement declares.
func (w *walker) declaredIn(n *sitter.Node) map[string]bool {
	out := map[string]bool{}
	add := func(name *sitter.Node) {
		for _, kind := range []string{"identifier", "shorthand_property_identifier_pattern"} {
			_ = walkFrom(name, kind, func(id *sitter.Node) error {
				out[extract.Text(id, w.source)] = true
				return nil
			})
		}
	}
	for kind, field := range map[string]string{
		"variable_declarator": "name", "required_parameter": "pattern", "optional_parameter": "pattern", "arrow_function": "parameter",
	} {
		_ = extract.WalkNamedDescendants(n, kind, func(d *sitter.Node) error {
			if name := d.ChildByFieldName(field); name != nil {
				add(name)
			}
			return nil
		})
	}
	return out
}

// isCallee reports whether an identifier is the function of a call.
func isCallee(id *sitter.Node) bool {
	p := id.Parent()
	if p.Kind() != "call_expression" {
		return false
	}
	fn := p.ChildByFieldName("function")
	return fn != nil && fn.Id() == id.Id()
}

func (w *walker) emitTags(c Component, name string) error {
	seen := map[string]bool{}
	for _, tag := range c.Tags {
		if seen[tag.Name] {
			continue
		}
		seen[tag.Name] = true
		target := tag.Name
		if c.Registered && !w.isModuleName(target) {
			target = extract.PrefixVueComponent + target
		}
		line := 1 + strings.Count(string(c.Source[:tag.At]), "\n")
		if err := w.emit.Edge(extract.EmittedEdge{
			SourceQualified: name, TargetQualified: target, Kind: model.EdgeCalls, Line: &line, Confidence: extract.ConfidenceStatic,
		}); err != nil {
			return err
		}
	}
	return nil
}

// emitLazyComponent references the component a literal `import("./Card.svelte")`
// loads. The names given to what it returns are not followed.
func (w *walker) emitLazyComponent(call *sitter.Node, source string) error {
	module := w.loadedModule(call)
	name := ComponentName(module)
	if name == "" {
		return nil
	}
	line := extract.Line(call.StartPosition())
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified: source, TargetQualified: name, Kind: model.EdgeReferences, Line: &line,
		Confidence: extract.ConfidenceStatic, TargetImportPath: module, TargetInPackage: name,
	})
}

// loadedModule returns the module a literal `import("./x")` names, or "".
func (w *walker) loadedModule(call *sitter.Node) string {
	args := call.ChildByFieldName("arguments")
	if args == nil || args.NamedChildCount() == 0 || args.NamedChild(0).Kind() != "string" {
		return ""
	}
	return w.importModule(args.NamedChild(0))
}

// memberEmitter puts what a script declares under its component. The edges wait
// for the last symbol, as a function may be used before it is declared.
type memberEmitter struct {
	extract.Emitter
	component string
	members   map[string]bool
	edges     []extract.EmittedEdge
}

func (m *memberEmitter) Symbol(s extract.EmittedSymbol) error {
	if s.ParentQualified == "" {
		m.members[s.Name] = true
		s.ParentQualified = m.component
	} else {
		s.ParentQualified = m.component + "." + s.ParentQualified
	}
	s.Qualified = m.component + "." + s.Qualified
	return m.Emitter.Symbol(s)
}

func (m *memberEmitter) Edge(e extract.EmittedEdge) error {
	m.edges = append(m.edges, e)
	return nil
}

func (m *memberEmitter) flush() error {
	for _, e := range m.edges {
		e.SourceQualified, _ = m.member(e.SourceQualified)
		if e.TargetImportPath == "" && e.Kind != model.EdgeImports {
			target, known := m.member(e.TargetQualified)
			if !known && !extract.IsSyntheticQualified(target) {
				continue // a browser global, a prop or a local: the script has no symbol for it
			}
			e.TargetQualified = target
		}
		if err := m.Emitter.Edge(e); err != nil {
			return err
		}
	}
	return nil
}

// member qualifies a name if the script declares its first part.
func (m *memberEmitter) member(name string) (qualified string, known bool) {
	if head, _, _ := strings.Cut(name, "."); m.members[head] {
		return m.component + "." + name, true
	}
	return name, false
}
