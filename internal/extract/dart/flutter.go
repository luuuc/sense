package dart

import (
	"slices"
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
	return w.edge(n, extract.EmittedEdge{SourceQualified: cl.runner(), TargetQualified: name, FieldChain: typed(cl.Name), Kind: model.EdgeCalls})
}

// runInherited calls what Flutter runs and a state does not write itself: a
// build it takes over from the app's class it extends, `class _NoteState
// extends InfoState<Note>`. The resolver finds it there.
func (w *walker) runInherited(n *sitter.Node, cl *class) error {
	extendsState := func(base string) bool {
		name, _ := SplitType(base)
		return name != "State" && strings.HasSuffix(name, "State")
	}
	if !slices.ContainsFunc(cl.Supers, extendsState) {
		return nil
	}
	for _, name := range []string{"build", "initState", "didChangeDependencies", "didUpdateWidget"} {
		if _, own := cl.Members[name]; own {
			continue
		}
		e := extract.EmittedEdge{SourceQualified: cl.runner(), TargetQualified: name, FieldChain: typed(cl.Name), Kind: model.EdgeCalls}
		if err := w.edge(n, e); err != nil {
			return err
		}
	}
	return nil
}

// runner is who Flutter runs the members of a class for: the widget of a
// state, or the class when it names none.
func (cl *class) runner() string {
	if cl.widget != "" {
		return cl.widget
	}
	return cl.Name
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
