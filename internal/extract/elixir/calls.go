package elixir

import (
	"cmp"
	"regexp"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// calls.go emits what each body calls. A call written with its module goes out
// in full, `Shop.Orders.all`. A bare one goes out as its name, `all`: the
// resolver looks in the module around it, then in what that module imports.

// scanBodies emits the calls of every body noted while declaring.
func (w *walker) scanBodies() {
	for i, b := range w.bodies {
		view := w.viewIn(b)
		if b.source == b.mod.Name && view != "" {
			b.mod.view = view
		}
		w.bodies[i].view = view
	}
	for _, b := range w.bodies {
		w.scan(b.node, b, false)
	}
}

// viewIn returns the view a body sets with `put_view(conn, OrderView)` or
// `plug :put_view, OrderView`: the renders after it name the files of that
// view. One set in the module holds for all its functions.
func (w *walker) viewIn(b body) string {
	view := ""
	read := func(c *sitter.Node) error {
		name := w.calledName(c)
		args := namedChildren(firstOf(c, "arguments"))
		if name == "plug" && len(args) > 0 && w.atom(args[0]) == "put_view" {
			name = "put_view"
		}
		for _, arg := range args {
			if name == "put_view" && arg.Kind() == "alias" && view == "" {
				view = b.mod.Expand(w.text(arg))
			}
		}
		return nil
	}
	if b.node.Kind() == "call" {
		_ = read(b.node)
	}
	_ = extract.WalkNamedDescendants(b.node, "call", read)
	return view
}

// scan reads n and what is under it. quoted is inside a `quote`: its aliases
// and imports are for another module.
func (w *walker) scan(n *sitter.Node, b body, quoted bool) {
	switch n.Kind() {
	case "call":
		name := w.calledName(n)
		if directives[name] && !quoted {
			w.directive(n, b.mod, name)
			return
		}
		quoted = quoted || name == "quote"
		if n.Id() != b.skip {
			w.call(n, b, name)
		}
	case "unary_operator":
		w.capture(n, b)
	case "binary_operator":
		w.pipe(n, b)
	case "sigil":
		w.sigil(n, b)
		return
	case "string":
		w.templateName(n, b)
	}
	for _, c := range namedChildren(n) {
		w.scan(c, b, quoted)
	}
}

// call emits the edge of one call.
func (w *walker) call(n *sitter.Node, b body, name string) {
	if name != "" {
		if _, defines := definitions[name]; !defines && !directives[name] {
			w.edge(n, b.source, name, model.EdgeCalls)
			w.render(n, b, name, "")
			w.plug(n, b, name)
		}
		return
	}
	target := n.ChildByFieldName("target")
	if target == nil || target.Kind() != "dot" {
		return
	}
	right := target.ChildByFieldName("right")
	if right == nil || right.Kind() != "identifier" {
		return // `fun.(x)` calls a value
	}
	on, called := w.valueOf(target.ChildByFieldName("left"), b.mod), w.text(right)
	if on.module != "" {
		w.edge(n, b.source, on.module+"."+called, model.EdgeCalls)
		w.render(n, b, called, on.module)
	}
	if on.key != "" {
		w.edge(n, b.source, extract.PrefixElixirConfig+on.key+"#"+called, model.EdgeCalls)
	}
}

// pipe emits `order |> total`: a bare name after a pipe is a call.
func (w *walker) pipe(n *sitter.Node, b body) {
	if f := n.ChildByFieldName("right"); f != nil && f.Kind() == "identifier" && w.text(n.ChildByFieldName("operator")) == "|>" {
		w.edge(f, b.source, w.text(f), model.EdgeCalls)
	}
}

// plug emits `plug :load_order`, also `plug :load_order when action in [:show]`:
// a function of the module that runs before each action.
func (w *walker) plug(n *sitter.Node, b body, called string) {
	arg := firstArgument(n)
	if called != "plug" || arg == nil {
		return
	}
	if arg.Kind() == "binary_operator" {
		arg = arg.ChildByFieldName("left")
	}
	if f := w.atom(arg); f != "" {
		w.edge(n, b.source, f, model.EdgeCalls)
	}
}

// capture emits `&all/1`, a bare function handed over as a value. One written
// with its module, `&Orders.all/1`, holds a call and is read as one.
func (w *walker) capture(n *sitter.Node, b body) {
	arity := n.ChildByFieldName("operand")
	if w.text(n.ChildByFieldName("operator")) != "&" || arity == nil || arity.Kind() != "binary_operator" {
		return
	}
	if f := arity.ChildByFieldName("left"); f != nil && f.Kind() == "identifier" && w.text(arity.ChildByFieldName("operator")) == "/" {
		w.edge(n, b.source, w.text(f), model.EdgeCalls)
	}
}

// render emits what a render names in another module. `OrderView.render("show.html")`
// and `render(OrderView, "show.html")` name a template file of that view, and
// so does `Phoenix.View.render(__MODULE__, "show.html")`. In a
// controller `render(conn, :show)` names the function `show` of the view it
// set, or of the module that goes with it, OrderHTML or OrderJSON for
// OrderController.
func (w *walker) render(n *sitter.Node, b body, called, view string) {
	if !strings.HasPrefix(called, "render") {
		return
	}
	function := ""
	for _, arg := range namedChildren(firstOf(n, "arguments")) {
		if named := w.valueOf(arg, b.mod).module; named != "" {
			view = named
		}
		if file := w.stringOf(arg); file != "" && view != "" {
			w.named[arg.Id()] = true
			w.edge(n, b.source, extract.PrefixPhoenixTemplate+view+"/"+file, model.EdgeCalls)
		}
		if function == "" {
			function = w.atom(arg)
		}
	}
	if view != "" || function == "" {
		return
	}
	if set := cmp.Or(b.view, b.mod.view); set != "" {
		w.edge(n, b.source, set+"."+function, model.EdgeCalls)
	} else if controller, ok := strings.CutSuffix(b.mod.Name, "Controller"); ok {
		w.edge(n, b.source, controller+"HTML."+function, model.EdgeCalls)
		w.edge(n, b.source, controller+"JSON."+function, model.EdgeCalls)
	}
}

// templateName emits the template a string names when it is the name of a
// file, "show.html": one of the module around it, or of the view its
// controller renders with. A function may only hand the name to the render,
// and still that file is what gets rendered. The resolver drops the edge
// where the module owns no such file.
func (w *walker) templateName(n *sitter.Node, b body) {
	file := w.stringOf(n)
	if w.named[n.Id()] || !templateFile.MatchString(file) {
		return
	}
	view := cmp.Or(b.view, b.mod.view)
	if view == "" {
		view = b.mod.Name
		if controller, ok := strings.CutSuffix(view, "Controller"); ok {
			view = controller + "View"
		}
	}
	w.edge(n, b.source, extract.PrefixPhoenixTemplate+view+"/"+file, model.EdgeCalls)
}

// templateFile is a file name with its format, and no folder.
var templateFile = regexp.MustCompile(`^[\w-]+\.[a-z]+$`)

// sigil reads a `~H` block: a template written inside a function.
func (w *walker) sigil(n *sitter.Node, b body) {
	content := firstOf(n, "quoted_content")
	if content == nil || w.text(firstOf(n, "sigil_name")) != "H" || w.lineStarts != nil {
		return
	}
	start, end := int(content.StartByte()), int(content.EndByte())
	w.embedded(w.source[start:end], start, w.source, true, b)
}
