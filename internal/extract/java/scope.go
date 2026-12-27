package java

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// scope is one lexical level of names: a class's fields, a method's
// parameters, a block's locals. A type may be a chain
// (chain.go). A variable whose type the source does not
// write (`var x = find()`, a lambda's `x ->`) is in vars with type "", so it
// still hides a field of its name. types holds the type parameters declared at
// this level, each with its bound, or "" when it has none.
type scope struct {
	outer *scope
	vars  map[string]string
	types map[string]string
}

func (s *scope) set(name, typ string) {
	if s.vars == nil {
		s.vars = map[string]string{}
	}
	s.vars[name] = typ
}

// variable returns the written type of the nearest variable called name.
func (s *scope) variable(name string) (typ string, found bool) {
	for ; s != nil; s = s.outer {
		if typ, ok := s.vars[name]; ok {
			return typ, true
		}
	}
	return "", false
}

// typeNamed replaces a type parameter in scope with its bound.
func (s *scope) typeNamed(name string) string {
	for ; s != nil; s = s.outer {
		if bound, ok := s.types[name]; ok {
			return bound
		}
	}
	return name
}

// opensScope are the nodes a variable declared inside does not outlive. An
// `if` is not one: `if (!(o instanceof Pay p)) return;` leaves p in scope.
var opensScope = map[string]bool{
	"block": true, "for_statement": true, "enhanced_for_statement": true,
	"try_with_resources_statement": true, "catch_clause": true, "switch_rule": true,
	"switch_block_statement_group": true, "lambda_expression": true,
}

// declareTypeParameters opens a scope holding n's own type parameters.
func (w *walker) declareTypeParameters(n *sitter.Node, outer *scope) *scope {
	s := &scope{outer: outer, types: map[string]string{}}
	for _, p := range children(childOfKind(n, "type_parameters")) {
		s.types[w.text(childOfKind(p, "type_identifier"))] = w.typeName(firstChild(childOfKind(p, "type_bound")), outer)
	}
	return s
}

// declareParameters adds a method's or a lambda's parameters to s: a formal
// list, an untyped list (`(a, b) ->`) or a single name (`a ->`).
func (w *walker) declareParameters(params *sitter.Node, c code) {
	if params == nil {
		return
	}
	if params.Kind() == "identifier" {
		c.vars.set(w.text(params), "")
		return
	}
	for _, p := range children(params) {
		if p.Kind() == "identifier" {
			c.vars.set(w.text(p), "")
			continue
		}
		w.declare(p, c)
	}
}

// declares are the nodes that name a variable inside code.
var declares = map[string]bool{
	"local_variable_declaration": true, "resource": true, "catch_formal_parameter": true,
	"enhanced_for_statement": true, "instanceof_expression": true,
	"type_pattern": true, "record_pattern_component": true,
}

// declare adds the variables n declares to c's scope and returns their written
// type. `var` takes the type of its initializer (valueType), except in a loop,
// where it is that of one element.
func (w *walker) declare(n *sitter.Node, c code) string {
	typ := w.typeName(declaredType(n), c.vars)
	names := []*sitter.Node{n}
	if vars := declarators(n); len(vars) > 0 {
		names = vars
	}
	for _, v := range names {
		name := v.ChildByFieldName("name")
		if name == nil {
			name = childOfKind(v, "identifier") // a pattern has no field names
		}
		if name == nil || (n.Kind() == "instanceof_expression" && n.ChildByFieldName("name") == nil) {
			continue // `o instanceof Pay` declares nothing
		}
		t := typ
		if t == "var" {
			t = ""
			if n.Kind() != "enhanced_for_statement" {
				t = w.valueType(v.ChildByFieldName("value"), c)
			}
		}
		c.vars.set(w.text(name), t)
	}
	return typ
}

func declarators(n *sitter.Node) []*sitter.Node {
	var out []*sitter.Node
	for _, c := range children(n) {
		if c.Kind() == "variable_declarator" {
			out = append(out, c)
		}
	}
	return out
}

// declaredType is the type node of a declaration: a field on most of them,
// the right side of an instanceof, the one type of a catch, and the first
// type child of a pattern or a varargs parameter.
func declaredType(n *sitter.Node) *sitter.Node {
	for _, field := range []string{"type", "right"} {
		if t := n.ChildByFieldName(field); t != nil {
			return t
		}
	}
	holder := n
	if t := childOfKind(n, "catch_type"); t != nil {
		if len(children(t)) != 1 {
			return nil // `catch (A | B e)`: neither one
		}
		holder = t
	}
	for _, c := range children(holder) {
		if isType(c.Kind()) {
			return c
		}
	}
	return nil
}

func isType(kind string) bool {
	return kind == "type_identifier" || kind == "scoped_type_identifier" || kind == "generic_type"
}

// typeName reduces a written type to the name the resolver binds: a generic
// type is its base, an array its element, a qualified type keeps its
// qualifier, a type parameter is its bound. A primitive names nothing.
func (w *walker) typeName(n *sitter.Node, s *scope) string {
	if n == nil {
		return ""
	}
	switch n.Kind() {
	case "generic_type":
		return w.typeName(firstChild(n), s)
	case "array_type":
		return w.typeName(n.ChildByFieldName("element"), s)
	case "type_identifier":
		return s.typeNamed(w.text(n))
	case "scoped_type_identifier":
		return strings.Join(strings.Fields(w.text(n)), "")
	}
	return ""
}

// langTypes are the java.lang types a field commonly holds and a call
// commonly goes through. They name no class of the repo.
var langTypes = map[string]bool{
	"Boolean": true, "Byte": true, "Character": true, "Class": true, "Double": true,
	"Float": true, "Integer": true, "Long": true, "Number": true, "Object": true,
	"Short": true, "String": true, "StringBuilder": true, "Void": true,
}
