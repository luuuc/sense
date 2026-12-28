package java

import (
	"strings"
	"unicode"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// target is what a call names, and how sure the source makes it. An empty
// name is a call that says nothing about the repo.
type target struct {
	name       string
	confidence float64
	// chain is set when the receiver's type is written in another file: the
	// way there, for the resolver to walk (chain.go).
	chain string
}

func static(name string) target { return target{name: name, confidence: extract.ConfidenceStatic} }

// walkCode visits everything under n.
func (w *walker) walkCode(n *sitter.Node, c code) error {
	for _, child := range children(n) {
		if err := w.visit(child, c); err != nil {
			return err
		}
	}
	return nil
}

// visit emits the call n makes, if any, and walks into it with the variables
// it declares in scope: a loop, catch or lambda declares its own before its
// body, any other declaration after its value.
func (w *walker) visit(n *sitter.Node, c code) error {
	kind := n.Kind()
	switch {
	case classBodies[kind]:
		return w.walkClass(n, c, false)
	case kind == "object_creation_expression" || kind == "enum_constant":
		return w.visitCreation(n, c)
	case kind == "method_invocation" || kind == "method_reference":
		if err := w.emitCall(n, c.src, w.callTarget(n, c)); err != nil {
			return err
		}
	case opensScope[kind]:
		c.vars = &scope{outer: c.vars}
	}
	if kind == "lambda_expression" {
		w.declareParameters(n.ChildByFieldName("parameters"), c)
	}
	if kind == "enhanced_for_statement" {
		w.declare(n, c)
	}
	if err := w.walkCode(n, c); err != nil {
		return err
	}
	if declares[kind] && !opensScope[kind] {
		w.declare(n, c)
	}
	return nil
}

// visitCreation walks a `new Task(args) { body }` or an enum constant: it calls
// the class, the arguments are the surrounding code's, and the body is a class
// of its own.
func (w *walker) visitCreation(n *sitter.Node, c code) error {
	typ := w.typeName(n.ChildByFieldName("type"), c.vars)
	if err := w.emitCall(n, c.src, creation(typ, c)); err != nil {
		return err
	}
	for _, child := range children(n) {
		var err error
		if child.Kind() == "class_body" {
			err = w.walkAnonymous(child, typ, c)
		} else {
			err = w.visit(child, c)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// creation is the call `new typ()` makes, to the class as in the C# lane, so
// that its callers are who creates it. A class creating itself in a field
// (`static final Task ONE = new Task()`) says nothing.
func creation(typ string, c code) target {
	if typ == "" || langTypes[typ] || (typ == c.class.name && c.src == c.class.qualified) {
		return target{}
	}
	return static(typ)
}

// callTarget names what `m()`, `x.m()` or `x::m` calls.
func (w *walker) callTarget(n *sitter.Node, c code) target {
	recv, nameNode := n.ChildByFieldName("object"), n.ChildByFieldName("name")
	if n.Kind() == "method_reference" {
		parts := children(n)
		if len(parts) < 2 {
			return w.constructorReference(firstChild(n), c)
		}
		recv, nameNode = parts[0], parts[len(parts)-1]
	}
	name := w.text(nameNode)
	switch {
	case name == "":
		return target{}
	case recv == nil:
		return w.ownMethod(name, c.class)
	case recv.Kind() == "super":
		return onType(c.class.super, name, "super")
	case recv.Kind() == "this":
		return static(c.class.member(name))
	}
	return w.memberTarget(recv, name, c)
}

// constructorReference reads `Pay::new`. `Pay[]::new` creates no Pay.
func (w *walker) constructorReference(typ *sitter.Node, c code) target {
	switch {
	case typ == nil || typ.Kind() == "array_type":
		return target{}
	case typ.Kind() == "generic_type":
		return creation(w.typeName(typ, c.vars), c)
	}
	return creation(strings.Join(strings.Fields(w.text(typ)), ""), c)
}

// member names the method `this.name()` runs: the class's own, else the one
// its type has or inherits. A class langspec does not index has no symbol for
// its own.
func (cl *class) member(name string) string {
	if cl.methods[name] {
		if !cl.indexed {
			return ""
		}
		return join(cl.qualified, name)
	}
	if cl.typ == "" {
		return ""
	}
	return cl.typ + "." + name
}

// ownMethod names what a call with no receiver runs. The nearest class around
// it that declares the method wins, then the class a static import names, then
// the nearest named class that may inherit it, then the one class imported
// whole. Several of those make it a guess; otherwise only the name is known.
func (w *walker) ownMethod(name string, from *class) target {
	for cl := from; cl != nil; cl = cl.outer {
		if cl.methods[name] {
			return static(cl.member(name))
		}
	}
	if owner := w.staticNames[name]; owner != "" {
		return static(owner + "." + name)
	}
	for cl := from; cl != nil; cl = cl.outer {
		if cl.derived {
			return static(cl.member(name))
		}
	}
	switch len(w.staticStars) {
	case 0:
		return static(name)
	case 1:
		return static(w.staticStars[0] + "." + name)
	}
	return target{name: name, confidence: extract.ConfidenceNameCollision}
}

// memberTarget names what `recv.name` calls. A receiver whose type is known
// gives `Type.name`; anything else is a guess under decision 0003: the written
// text at ConfidenceNameCollision, or nothing for a common name.
func (w *walker) memberTarget(recv *sitter.Node, name string, c code) target {
	written := w.text(recv)
	switch recv.Kind() {
	case "string_literal", "class_literal":
		return target{}
	case "field_access":
		if cl, ok := w.outerThis(recv, c); ok {
			if cl == nil {
				return target{}
			}
			return static(cl.member(name))
		}
	}
	if typ := w.receiverType(recv, c); typ != "" {
		return onType(typ, name, written)
	}
	conf, ok := extract.BareNameEdge(name, commonNames)
	if !ok {
		return target{}
	}
	return target{name: written + "." + name, confidence: conf}
}

// outerThis reads `Outer.this`: ok says recv is one, and cl is the class it
// means, or nil when no class around has the name.
func (w *walker) outerThis(recv *sitter.Node, c code) (cl *class, ok bool) {
	if recv.ChildByFieldName("field").Kind() != "this" {
		return nil, false
	}
	for cl = c.class; cl != nil; cl = cl.outer {
		if cl.name == w.text(recv.ChildByFieldName("object")) {
			break
		}
	}
	return cl, true
}

// onType names a method of a receiver type, or nothing for a java.lang one.
// Behind a chain it is a guess until the resolver has walked it, and a common
// name says nothing of the receiver's text, which can be a long one.
func onType(typ, name, written string) target {
	switch {
	case typ == "" || langTypes[typ]:
		return target{}
	case !isChain(typ):
		return static(typ + "." + name)
	case !commonNames[name]:
		name = written + "." + name
	}
	return target{name, extract.ConfidenceNameCollision, typ}
}

// IsTypeName tells a type from a value or a method by Java's naming convention.
// The resolver relies on it to know `new Task()` from a call to a method.
func IsTypeName(name string) bool {
	return name != "" && unicode.IsUpper([]rune(name)[0])
}
