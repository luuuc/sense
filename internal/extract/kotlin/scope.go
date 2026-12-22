package kotlin

import (
	"slices"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// Scope is what one Kotlin file says about where its names live: the package
// every declaration in it belongs to, and the imports that bring other
// names in. Each import is an extract.Using the resolver's Kotlin lane
// (internal/resolve/kotlin.go) reads: an explicit import `a.b.C` maps the
// simple name C to a.b.C (an Alias, or its `as` name), a star import `a.b.*`
// opens the package a.b (a plain Target).
type Scope struct {
	Package string
	Imports []extract.Using
}

// FileScope reads a file's package header and imports.
func FileScope(root *sitter.Node, source []byte) Scope {
	var s Scope
	if root == nil {
		return s
	}
	for i := uint(0); i < root.NamedChildCount(); i++ {
		switch child := root.NamedChild(i); child.Kind() {
		case "package_header":
			s.Package = extract.Text(childOfKind(child, "identifier"), source)
		case "import_list":
			for j := uint(0); j < child.NamedChildCount(); j++ {
				s.Imports = append(s.Imports, importEntry(child.NamedChild(j), source))
			}
		}
	}
	return s
}

// importEntry reads one import header.
func importEntry(n *sitter.Node, source []byte) extract.Using {
	target := extract.Text(childOfKind(n, "identifier"), source)
	if hasChild(n, "wildcard_import") {
		return extract.Using{Target: target}
	}
	alias := target[strings.LastIndex(target, ".")+1:]
	if as := childOfKind(n, "import_alias"); as != nil {
		alias = extract.Text(childOfKind(as, "type_identifier"), source)
	}
	return extract.Using{Target: target, Alias: alias}
}

// Emitter wraps next so everything the file emits is qualified with its
// package and every edge carries its imports, then its own package as the
// star import Kotlin treats it as. The resolver finds the package by walking
// out of the source's scope, but an extension on a library type is scoped
// under a receiver the repo does not declare, and that walk stops short.
func (s Scope) Emitter(next extract.Emitter) extract.Emitter {
	usings := s.Imports
	if s.Package != "" {
		usings = append(slices.Clip(usings), extract.Using{Target: s.Package})
	}
	return extract.ScopedEmitter(next, s.Package, usings)
}
