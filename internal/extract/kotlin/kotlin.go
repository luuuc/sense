// Package kotlin is the dedicated Kotlin walker. Kotlin is served by the
// table-driven langspec registration, which declares no property node kind:
// a Spring service holding `private val repo: OrderRepository` records no
// relationship to OrderRepository, and a call through it (`repo.save(o)`)
// carries no receiver type, so it binds by bare name to whichever `save` the
// resolver reaches first.
//
// This package fixes those shapes: the holder edge a constructor `val`/`var`
// or a body property declares, and the typed receiver of a call through a
// property, a parameter or a local. It mirrors the C# lane
// (internal/extract/csharp) and stays a pure bytes-in, data-out walker.
//
// It EXTENDS the langspec entry rather than replacing it: langspec keeps the
// "kotlin" key and composes this walker in (internal/extract/langspec/kotlin.go).
// The generic pass emits symbols, inheritance and imports; this one emits
// composes and calls. The spec declares no CallTypes, because a call has
// exactly one owner and typing the receiver is the point of this lane.
package kotlin

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/grammars"
)

// Extractor implements extract.Extractor for Kotlin.
type Extractor struct{}

// Grammar returns the vendored tree-sitter Kotlin grammar.
func (Extractor) Grammar() *sitter.Language { return grammars.Kotlin() }

// Language returns the language key ("kotlin") this extractor extracts.
func (Extractor) Language() string { return "kotlin" }

// Extensions returns the file extensions this extractor claims.
func (Extractor) Extensions() []string { return []string{".kt", ".kts"} }

// Tier reports Kotlin's current support tier.
func (Extractor) Tier() extract.Tier { return extract.TierStandard }

// Extract walks one parsed Kotlin file and streams the composes and calls
// edges this lane owns. Symbols, inheritance and imports come from the
// langspec pass that runs before it.
func (Extractor) Extract(tree *sitter.Tree, source []byte, _ string, emit extract.Emitter) error {
	if tree == nil {
		return nil
	}
	w := &walker{source: source, emit: emit}
	if err := w.walk(tree.RootNode(), nil, nil); err != nil {
		return err
	}
	return emitMentions(tree.RootNode(), source, emit)
}

// walker carries the per-file state: the source bytes every node text is
// read from and the emitter edges stream to.
type walker struct {
	source []byte
	emit   extract.Emitter
}

// isClass matches the declarations that open a naming scope, the langspec
// spec's ClassTypes, so both passes qualify a symbol identically. A
// companion object is not one: langspec puts its members on the class.
func isClass(kind string) bool {
	return kind == "class_declaration" || kind == "object_declaration"
}

// walk descends the tree carrying the enclosing scope and the property-type
// table of the innermost class.
func (w *walker) walk(n *sitter.Node, scope []string, members map[string]string) error {
	switch {
	case isClass(n.Kind()):
		return w.walkClass(n, scope)
	case n.Kind() == "function_declaration":
		return w.walkFunc(n, scope, members)
	case classBodyCode[n.Kind()] && len(scope) > 0:
		f := &funcScope{members: members, locals: w.scoped(n, nil)}
		return w.walkCalls(n, qualify(scope), f)
	}
	return w.walkChildren(n, scope, members)
}

// classBodyCode are the parts of a class that run code outside any
// function: constructor defaults, property initializers, delegates and
// accessors, init blocks and secondary constructors. Their calls belong to
// the class, the symbol that runs them; without it `init { setup() }` would
// leave setup with no caller. A top-level property has no class to own its
// calls and stays unwalked.
var classBodyCode = map[string]bool{
	"primary_constructor": true, "property_declaration": true, "getter": true,
	"setter": true, "anonymous_initializer": true, "secondary_constructor": true,
}

func (w *walker) walkChildren(n *sitter.Node, scope []string, members map[string]string) error {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if err := w.walk(n.NamedChild(i), scope, members); err != nil {
			return err
		}
	}
	return nil
}

// declName reads a declaration's name the way langspec does for this
// grammar, which has no name field: the first identifier child.
func declName(n *sitter.Node, source []byte) string {
	if id := declNameNode(n); id != nil {
		return extract.Text(id, source)
	}
	return ""
}

// declNameNode is the identifier child declName reads, or nil.
func declNameNode(n *sitter.Node) *sitter.Node {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		switch child := n.NamedChild(i); child.Kind() {
		case "type_identifier", "simple_identifier":
			return child
		}
	}
	return nil
}

// qualify joins a scope into the dotted qualified name langspec writes.
func qualify(scope []string) string { return strings.Join(scope, ".") }

// walkClass emits the class's holder edges, then walks its body with the
// property-type table it just built. A nested class gets its own table: only
// an inner class sees its outer's properties, and that is rare enough to
// leave untyped.
func (w *walker) walkClass(n *sitter.Node, scope []string) error {
	name := declName(n, w.source)
	if name == "" {
		return w.walkChildren(n, scope, nil)
	}
	inner := append(append([]string{}, scope...), name)
	members, err := w.collectMembers(n, name, qualify(inner))
	if err != nil {
		return err
	}
	if err := w.emitSupertypeArguments(n, name, qualify(inner)); err != nil {
		return err
	}
	return w.walkChildren(n, inner, members)
}

// walkFunc streams every call in one function body, typing receivers from
// the class's properties, the function's parameters and its locals. A
// top-level extension function is scoped under the type it extends, as the
// langspec pass names it.
func (w *walker) walkFunc(n *sitter.Node, scope []string, members map[string]string) error {
	if len(scope) == 0 {
		if recv := ExtensionReceiver(n, w.source); recv != "" {
			scope = []string{recv}
		}
	}
	inner := append(append([]string{}, scope...), declName(n, w.source))
	f := &funcScope{members: members, locals: w.scoped(n, nil)}
	return w.walkCalls(n, qualify(inner), f)
}
