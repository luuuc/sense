package tsjs

import (
	"path"
	"slices"
	"strings"
	"unicode"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/extract/angular"
	"github.com/luuuc/sense/internal/model"
)

// Angular joins its classes in ways no call shows. In a file that imports from
// @angular/core:
//
//   - `pay = inject(PayService)` types the field, as a constructor parameter does.
//   - A field that computes its value (`total = computed(() => ...)`) is a
//     member with calls of its own, read as `this.total` or `cart.total`.
//   - The class calls what Angular runs when it makes one: the constructor,
//     those fields, the lifecycle hooks and `@HostListener` methods.
//   - A component calls the components it imports and its template: the one
//     written inside, or through ng-template:<path> the file (extract/angular).
//   - `selector: 'app-row'` emits ng-selector:app-row, which stands for the class.
//   - A class handed to a call is referenced: `dialog.open(CartDialog)`.
//   - A route calls its component, also one that is loaded late.
//
// Modules (NgModule) are left out: what one makes available, few of those that
// import it use.

// isAngularFile reports whether the file uses Angular.
func (w *walker) isAngularFile() bool {
	for _, b := range w.imports {
		if strings.HasPrefix(b.module, "@angular/") {
			return true
		}
	}
	return false
}

// injected names the class of `inject(PayService)`, or "".
func (w *walker) injected(value *sitter.Node) string {
	if !w.angular || value == nil || value.Kind() != "call_expression" || extract.Text(value.ChildByFieldName("function"), w.source) != "inject" {
		return ""
	}
	if args := value.ChildByFieldName("arguments"); args.NamedChildCount() > 0 && args.NamedChild(0).Kind() == "identifier" {
		if name := extract.Text(args.NamedChild(0), w.source); isClassName(name) {
			return w.repoType(name)
		}
	}
	return ""
}

// isClassName tells `CartDialog` from a function and from a token, CART_DIALOG.
func isClassName(name string) bool {
	return startsUpper(name) && strings.ContainsFunc(name, unicode.IsLower)
}

func startsUpper(name string) bool { return name != "" && name[0] >= 'A' && name[0] <= 'Z' }

// lifecycle are the methods Angular calls by their name.
var lifecycle = map[string]bool{
	"constructor": true, "ngOnInit": true, "ngOnChanges": true, "ngDoCheck": true, "ngOnDestroy": true,
	"ngAfterContentInit": true, "ngAfterContentChecked": true, "ngAfterViewInit": true, "ngAfterViewChecked": true,
	"transform": true, // of a pipe
}

// emitAngularClass emits what a class of an Angular file has beside its methods.
func (w *walker) emitAngularClass(class *sitter.Node, qualified string) error {
	body := class.ChildByFieldName("body")
	for i := uint(0); i < body.NamedChildCount(); i++ {
		if err := w.emitAngularMember(body.NamedChild(i), qualified); err != nil {
			return err
		}
	}
	for _, d := range decoratorsOf(class) {
		name, args := decoratorCall(d, w.source)
		if (name == "Component" || name == "Directive") && args.NamedChildCount() > 0 {
			return w.emitComponentOptions(args.NamedChild(0), qualified)
		}
	}
	return nil
}

func (w *walker) emitAngularMember(n *sitter.Node, class string) error {
	name := extract.Text(n.ChildByFieldName("name"), w.source)
	switch n.Kind() {
	case "method_definition":
		listens := slices.ContainsFunc(decoratorsOf(n), func(d *sitter.Node) bool {
			name, _ := decoratorCall(d, w.source)
			return name == "HostListener"
		})
		if lifecycle[name] || listens {
			return w.emitRun(class, class+"."+name, model.EdgeCalls, n)
		}
	case "public_field_definition":
		value := n.ChildByFieldName("value")
		if value == nil || w.injected(value) != "" {
			return nil
		}
		if !computes(value) {
			return w.walkBodyEdges(value, class)
		}
		if err := w.emit.Symbol(extract.EmittedSymbol{
			Name: name, Qualified: class + "." + name, Kind: model.KindMethod, ParentQualified: class,
			Visibility: w.methodVisibility(strings.Split(class, ".")),
			LineStart:  extract.Line(n.StartPosition()), LineEnd: extract.Line(n.EndPosition()),
			Docstring: docstringFor(n, w.source),
		}); err != nil {
			return err
		}
		if err := w.emitRun(class, class+"."+name, model.EdgeCalls, n); err != nil {
			return err
		}
		if value.Kind() == "arrow_function" {
			value = value.ChildByFieldName("body") // its parameters are read from the parent
		}
		return w.walkBodyEdges(value, class+"."+name)
	}
	return nil
}

// computes reports whether a field's value runs code of the class or of a
// function written there, so that it is worth following by itself.
func computes(value *sitter.Node) bool {
	found := false
	for _, kind := range []string{"this", "arrow_function", "function_expression"} {
		_ = walkFrom(value, kind, func(*sitter.Node) error { found = true; return nil })
	}
	if value.Kind() == "call_expression" {
		_ = extract.WalkNamedDescendants(value, "member_expression", func(m *sitter.Node) error {
			found = found || m.ChildByFieldName("object").Kind() == "call_expression" // `inject(Pay).total$`
			return nil
		})
	}
	return found
}

// emitRun emits an edge at n's line.
func (w *walker) emitRun(source, target string, kind model.EdgeKind, n *sitter.Node) error {
	line := extract.Line(n.StartPosition())
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified: source, TargetQualified: target, Kind: kind, Line: &line, Confidence: extract.ConfidenceStatic,
	})
}

// emitComponentOptions reads the object a @Component or @Directive is given.
func (w *walker) emitComponentOptions(options *sitter.Node, class string) error {
	for i := uint(0); i < options.NamedChildCount(); i++ {
		pair := options.NamedChild(i)
		value := pair.ChildByFieldName("value")
		if pair.Kind() != "pair" || value == nil {
			continue
		}
		var err error
		switch extract.Text(pair.ChildByFieldName("key"), w.source) {
		case "selector":
			err = w.emitSelectors(value, class)
		case "imports", "hostDirectives":
			err = w.emitImported(value, class)
		case "template":
			err = w.emitInlineTemplate(value, class)
		case "templateUrl":
			if file := w.siblingFile(w.literal(value)); strings.HasSuffix(file, angular.Extension) {
				err = w.emitRun(class, extract.PrefixNgTemplate+file, model.EdgeCalls, value)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// literal is the text of a string or of a template string, with any `${}` as
// written.
func (w *walker) literal(n *sitter.Node) string {
	if n.Kind() != "string" && n.Kind() != "template_string" {
		return ""
	}
	return strings.Trim(extract.Text(n, w.source), "'\"`")
}

// siblingFile is the repo path of a file named relative to this one.
func (w *walker) siblingFile(name string) string { return path.Join(path.Dir(w.filePath), name) }

// emitSelectors emits ng-selector:<name> of the class for each alternative of a
// selector that is a tag. One that is only an attribute, `[appAutofocus]`, is a
// directive.
func (w *walker) emitSelectors(value *sitter.Node, class string) error {
	if strings.Contains(w.filePath, ".stories.") || strings.Contains(w.filePath, ".spec.") {
		return nil // a stand-in for the component that has this selector
	}
	seen := map[string]bool{}
	for _, s := range strings.Split(w.literal(value), ",") {
		name, _, _ := strings.Cut(strings.TrimSpace(s), ":")
		tag, _, _ := strings.Cut(name, "[")
		if !strings.Contains(tag, "-") || seen[tag] {
			continue
		}
		seen[tag] = true
		line := extract.Line(value.StartPosition())
		if err := w.emit.Symbol(extract.EmittedSymbol{
			Name: tag, Qualified: extract.PrefixNgSelector + tag, Kind: model.KindConstant, Visibility: "public",
			Receiver: class, LineStart: line, LineEnd: line,
		}); err != nil {
			return err
		}
	}
	return nil
}

// emitImported calls each class in `imports: [Row, SharedModule]` that is no
// module.
func (w *walker) emitImported(list *sitter.Node, class string) error {
	for i := uint(0); list.Kind() == "array" && i < list.NamedChildCount(); i++ {
		n := list.NamedChild(i)
		name := extract.Text(n, w.source)
		if n.Kind() != "identifier" || !isClassName(name) || strings.HasSuffix(name, "Module") {
			continue
		}
		if err := w.emitRun(class, name, model.EdgeCalls, n); err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) emitInlineTemplate(value *sitter.Node, class string) error {
	for _, u := range angular.ReadTemplate([]byte(w.literal(value))) {
		if err := w.emit.Edge(u.Edge(class, class, extract.Line(value.StartPosition())-1)); err != nil {
			return err
		}
	}
	return nil
}

// emitAngularUses emits what a body uses without calling it: a member read
// through a typed receiver, and a class handed to a call.
func (w *walker) emitAngularUses(body *sitter.Node, source string, locals receiverTypes) error {
	seen := map[string]bool{}
	reference := func(target string, n *sitter.Node) error {
		if target == "" || target == source || seen[target] {
			return nil
		}
		seen[target] = true
		return w.emitRun(source, target, model.EdgeReferences, n)
	}
	if err := walkFrom(body, "member_expression", func(m *sitter.Node) error {
		if isCallee(m) {
			return nil
		}
		if target := w.typedTarget(m, locals); target != "" {
			return reference(target, m)
		}
		name := extract.Text(m.ChildByFieldName("property"), w.source)
		if m.ChildByFieldName("object").Kind() != "this" || w.class == "" || w.members[name] != "" { // a typed field has no symbol
			return nil
		}
		return reference(w.class+"."+name, m)
	}); err != nil {
		return err
	}
	return walkFrom(body, "arguments", func(args *sitter.Node) error { return w.eachGivenClass(args, reference) })
}

// eachGivenClass visits the classes a call is given: `dialog.open(CartDialog)`.
func (w *walker) eachGivenClass(args *sitter.Node, visit func(string, *sitter.Node) error) error {
	if extract.Text(args.Parent().ChildByFieldName("function"), w.source) == "inject" {
		return nil
	}
	for i := uint(0); i < args.NamedChildCount(); i++ {
		arg := args.NamedChild(i)
		if name := extract.Text(arg, w.source); arg.Kind() == "identifier" && isClassName(name) && w.repoType(name) != "" {
			if err := visit(name, arg); err != nil {
				return err
			}
		}
	}
	return nil
}

// emitRoutes calls the component of each route of the file from what holds the
// route: `{ path: 'cart', component: Cart }`, or late,
// `loadComponent: () => import('./cart').then((m) => m.Cart)`.
func (w *walker) emitRoutes(root *sitter.Node) error {
	if !w.angular {
		return nil
	}
	return extract.WalkNamedDescendants(root, "pair", func(pair *sitter.Node) error {
		value, source := pair.ChildByFieldName("value"), w.holderOf(pair)
		if value == nil || source == "" {
			return nil
		}
		switch extract.Text(pair.ChildByFieldName("key"), w.source) {
		case "component":
			if name := extract.Text(value, w.source); value.Kind() == "identifier" && isClassName(name) {
				return w.emitRun(source, name, model.EdgeCalls, value)
			}
		case "loadComponent", "loadChildren":
			return w.emitLateRoute(value, source)
		}
		return nil
	})
}

// holderOf names the constant or class a node is written in, or "".
func (w *walker) holderOf(n *sitter.Node) string {
	name := ""
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "variable_declarator", "class_declaration":
			name = extract.Text(p.ChildByFieldName("name"), w.source)
		case "decorator":
			class := p.Parent()
			if declared := class.ChildByFieldName("declaration"); declared != nil {
				class = declared
			}
			return extract.Text(class.ChildByFieldName("name"), w.source)
		}
	}
	return name
}

// emitLateRoute calls the name a route takes from the module it loads.
func (w *walker) emitLateRoute(value *sitter.Node, source string) error {
	module, name := "", ""
	_ = extract.WalkNamedDescendants(value, "call_expression", func(call *sitter.Node) error {
		if fn := call.ChildByFieldName("function"); fn != nil && fn.Kind() == "import" {
			module = w.loadedModule(call)
		}
		return nil
	})
	_ = extract.WalkNamedDescendants(value, "arrow_function", func(fn *sitter.Node) error { // `(m) => m.Cart`
		if body := fn.ChildByFieldName("body"); body.Kind() == "member_expression" {
			name = extract.Text(body.ChildByFieldName("property"), w.source)
		}
		return nil
	})
	if module == "" || name == "" {
		return nil
	}
	line := extract.Line(value.StartPosition())
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified: source, TargetQualified: name, Kind: model.EdgeCalls, Line: &line,
		Confidence: extract.ConfidenceStatic, TargetImportPath: module, TargetInPackage: name,
	})
}
