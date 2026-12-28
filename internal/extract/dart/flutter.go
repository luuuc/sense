package dart

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// flutter.go joins a widget to the code Flutter runs for it. Nothing in the
// source calls `build`: whoever puts a widget on screen makes one, and Flutter
// does the rest. So a widget calls the members it overrides for that, and those
// of its state, `class _CartState extends State<Cart>`.

// lifecycle are the members Flutter runs that show nothing.
var lifecycle = map[string]bool{
	"createState": true, "initState": true, "didChangeDependencies": true, "didUpdateWidget": true,
}

// runByFlutter calls an overriding member from its widget when it is one of the
// lifecycle, or makes part of the screen: it returns a widget or takes the
// BuildContext, as `build` and what an app's own base page asks for do.
func (w *walker) runByFlutter(n, sig *sitter.Node, cl *class) error {
	name := w.memberName(sig)
	if name == "" || cl.isExtension || !lifecycle[name] && !w.makesScreen(sig) {
		return nil
	}
	widget := cl.widget
	if widget == "" {
		widget = cl.Name
	}
	return w.edge(n, extract.EmittedEdge{SourceQualified: widget, TargetQualified: name, FieldChain: typed(cl.Name), Kind: model.EdgeCalls})
}

func (w *walker) makesScreen(sig *sitter.Node) bool {
	if strings.HasSuffix(typeName(firstType(w.types(namedChildren(sig)))), "Widget") {
		return true
	}
	for _, p := range namedChildren(firstOf(sig, "formal_parameter_list")) {
		if firstType(w.types(namedChildren(p))) == "BuildContext" {
			return true
		}
	}
	return false
}

// overrides reports whether `@override` is written before child i of a body.
func (w *walker) overrides(body *sitter.Node, i uint) bool {
	for ; i > 0 && body.NamedChild(i-1).Kind() == "annotation"; i-- {
		if w.text(body.NamedChild(i-1).ChildByFieldName("name")) == "override" {
			return true
		}
	}
	return false
}
