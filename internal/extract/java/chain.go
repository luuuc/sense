package java

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// chain.go types a receiver. Often its own file does not say: `assets` may be
// a field of a parent class, and `ctx.getPeContext()` has the type that method
// declares. The walker then writes the way there as a chain, a type followed
// by the members to go through, and the resolver walks it over the members of
// every file (internal/resolve/java.go):
//
//	assets.save()                     AssetController>assets
//	ctx.getPeContext().changeOwner()  TbContext>getPeContext()

// ChainStep separates the steps of a chain. A method step ends in "()".
const ChainStep = ">"

func isChain(typ string) bool { return strings.Contains(typ, ChainStep) }

// receiverType is the type of the value or class recv stands for, a chain to
// it, or "" when nothing written gives one.
func (w *walker) receiverType(recv *sitter.Node, c code) string {
	written := w.text(recv)
	switch recv.Kind() {
	case "this":
		return c.class.typ
	case "super":
		return c.class.super
	case "identifier", "type_identifier":
		if typ, isVariable := c.vars.variable(written); isVariable {
			return typ
		}
		if IsTypeName(written) {
			return written
		}
		return c.class.inheritedField(written)
	case "field_access":
		field := w.text(recv.ChildByFieldName("field"))
		if recv.ChildByFieldName("object").Kind() == "this" {
			if typ, own := c.class.fields.vars[field]; own {
				return typ
			}
			return c.class.inheritedField(field)
		}
		if IsTypeName(field) {
			return written // `Outer.Inner`, `a.b.Money`
		}
	case "scoped_type_identifier":
		return written
	}
	return w.valueType(recv, c)
}

// valueType is the type of an expression: the class it constructs, the type it
// is cast to, or a chain to what the method it calls returns.
func (w *walker) valueType(n *sitter.Node, c code) string {
	if n == nil {
		return ""
	}
	switch n.Kind() {
	case "parenthesized_expression":
		return w.valueType(firstChild(n), c)
	case "object_creation_expression", "cast_expression":
		return w.typeName(n.ChildByFieldName("type"), c.vars)
	case "method_invocation":
		return w.returnType(n, c)
	}
	return ""
}

func (w *walker) returnType(call *sitter.Node, c code) string {
	name := w.text(call.ChildByFieldName("name"))
	var typ string
	if recv := call.ChildByFieldName("object"); recv != nil {
		typ = w.receiverType(recv, c)
	} else {
		own := w.ownMethod(name, c.class).name
		typ = own[:max(strings.LastIndex(own, "."), 0)]
	}
	if typ == "" || langTypes[typ] {
		return ""
	}
	return typ + ChainStep + name + "()"
}

// inheritedField is the chain to a field no scope around cl declares, as one of
// a parent class: that of the nearest class around it that extends one and has
// a symbol to climb from. It is "" when there is none.
func (cl *class) inheritedField(field string) string {
	for ; cl != nil; cl = cl.outer {
		if cl.indexed && cl.name != "" && cl.super != "" {
			return cl.qualified + ChainStep + field
		}
	}
	return ""
}
