package csharp

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// Scope is what one C# file says about where its names live: the namespace a
// file-scoped declaration (`namespace Shop.Orders;`) puts every type in, and
// the namespaces its using directives import.
//
// A block namespace (`namespace Shop.Orders { ... }`) needs no help: the
// generic pass already nests the types under it. A file-scoped one is a
// sibling of the declarations it governs in the grammar, so without this the
// types after it are indexed with no namespace at all, and two types of one
// name in different namespaces collide (grandnode2: 257 such names).
type Scope struct {
	Namespace string
	Usings    []extract.Using
}

// FileScope reads a file's file-scoped namespace and its using directives
// (extract.Using: target, alias, static), which the resolver reads as
// Request.Usings.
//
// Usings inside a block namespace count for the whole file, a small widening
// of the language's rule; a `global using` counts for its own file only.
func FileScope(root *sitter.Node, source []byte) Scope {
	var s Scope
	if root != nil {
		s.collect(root, source)
	}
	return s
}

func (s *Scope) collect(n *sitter.Node, source []byte) {
	for i := uint(0); i < n.NamedChildCount(); i++ {
		child := n.NamedChild(i)
		switch child.Kind() {
		case "file_scoped_namespace_declaration":
			s.Namespace = extract.Text(child.ChildByFieldName("name"), source)
		case "using_directive":
			if u := usingEntry(child, source); u.Target != "" {
				s.Usings = append(s.Usings, u)
			}
		case "namespace_declaration", "declaration_list":
			s.collect(child, source)
		}
	}
}

// usingEntry reads one using directive; its Target is "" when it names nothing.
func usingEntry(n *sitter.Node, source []byte) extract.Using {
	alias := n.ChildByFieldName("name")
	u := extract.Using{Static: isStaticUsing(n)}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if child := n.NamedChild(i); alias == nil || child.Id() != alias.Id() {
			u.Target = strings.TrimPrefix(extract.Text(child, source), "global::")
		}
	}
	if alias != nil {
		u.Alias = extract.Text(alias, source)
	}
	return u
}

func isStaticUsing(n *sitter.Node) bool {
	for i := uint(0); i < n.ChildCount(); i++ {
		if n.Child(i).Kind() == "static" {
			return true
		}
	}
	return false
}

// Emitter wraps next so that everything the file emits carries its scope: a
// file-scoped namespace prefixes every symbol and every edge source, exactly
// as nesting does for a block namespace, and every edge carries the usings the
// resolver binds written type names through (internal/resolve/csharp.go).
// The optional name streams are forwarded untouched: they carry bare names.
func (s Scope) Emitter(next extract.Emitter) extract.Emitter {
	return scopedEmitter{next: next, scope: s}
}

type scopedEmitter struct {
	next  extract.Emitter
	scope Scope
}

// prefix namespaces q; a synthetic (mediator:M) belongs to no namespace.
func (e scopedEmitter) prefix(q string) string {
	if e.scope.Namespace == "" || extract.IsSyntheticQualified(q) {
		return q
	}
	if q == "" {
		return e.scope.Namespace
	}
	return e.scope.Namespace + "." + q
}

func (e scopedEmitter) Symbol(s extract.EmittedSymbol) error {
	s.Qualified = e.prefix(s.Qualified)
	if s.ParentQualified != "" {
		s.ParentQualified = e.prefix(s.ParentQualified)
	}
	return e.next.Symbol(s)
}

func (e scopedEmitter) Edge(ed extract.EmittedEdge) error {
	if ed.SourceQualified != "" {
		ed.SourceQualified = e.prefix(ed.SourceQualified)
	}
	ed.Usings = e.scope.Usings
	return e.next.Edge(ed)
}

func (e scopedEmitter) MentionName(name string) error {
	if me, ok := e.next.(extract.MentionEmitter); ok {
		return me.MentionName(name)
	}
	return nil
}

func (e scopedEmitter) LangspecAnnotatedName(name string) error {
	if he, ok := e.next.(extract.LangspecHarvestEmitter); ok {
		return he.LangspecAnnotatedName(name)
	}
	return nil
}
