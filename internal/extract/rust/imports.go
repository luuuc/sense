package rust

// imports.go reads a file's `use` table and carries it onto call edges, and
// applies decision 0003's clause 2 to Rust.
//
// `use crate::service::{MediaService, room::RoomService as Rooms};` maps
// MediaService and Rooms to their full paths. A call whose head is one of
// those names (`MediaService::new()`, `Rooms::create()`, a typed
// `svc.load()` that became `MediaService::load`) carries the full path in
// TargetImportPath, and the resolver binds it in the module that defines it
// (resolve/rust.go). A path written out in full (`crate::helpers::f()`) needs
// no `use`. A glob (`use x::*`) names nothing in particular; it only keeps
// the file's bare names unannotated (callPath).

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// rustCommonNames is Rust's common-name set for the receiver/confidence law's
// clause 2 (decision 0003): a method call on an untyped receiver to one of
// these names is not emitted, because a match by name alone is overwhelmingly
// false. They are the std Option/Result/iterator/collection/smart-pointer
// methods every Rust file calls; on synctv they were the top of the 0.3 layer
// (clone 4,912, is_empty 1,231, as_ref 868, len 811 ...). Per-language data
// owned by this package, never shared across languages.
var rustCommonNames = map[string]bool{
	"and_then": true, "as_deref": true, "as_mut": true, "as_ref": true,
	"as_str": true, "borrow": true, "borrow_mut": true, "clone": true,
	"cloned": true, "collect": true, "contains": true, "contains_key": true,
	"count": true, "entry": true, "expect": true, "extend": true, "filter": true,
	"filter_map": true, "find": true, "first": true, "get": true, "get_mut": true,
	"insert": true, "into": true, "into_inner": true, "into_iter": true,
	"is_empty": true, "is_err": true, "is_none": true, "is_ok": true,
	"is_some": true, "iter": true, "iter_mut": true, "join": true, "keys": true,
	"last": true, "len": true, "lock": true, "map": true, "map_err": true,
	"next": true, "ok": true, "ok_or": true, "ok_or_else": true, "parse": true,
	"pop": true, "push": true, "push_str": true, "read": true, "remove": true,
	"send": true, "split": true, "take": true, "to_owned": true,
	"to_string": true, "trim": true, "unwrap": true, "unwrap_or": true,
	"unwrap_or_default": true, "unwrap_or_else": true, "values": true,
	"write": true,
}

// useTable maps a name a file brought into scope to the full path it names.
type useTable map[string]string

// collectUses reads every `use` declaration in the tree, inline modules
// included: the table is file-wide, like the receiver tables. open reports
// that a bare name may come from somewhere the table cannot say: a glob
// (`use x::*`) outside an inline module, or a file-level `include!`.
func collectUses(root *sitter.Node, nodes *extract.NodeIndex, source []byte) (uses useTable, open bool) {
	uses = useTable{}
	// The visitor never errors, so neither does the walk.
	_ = nodes.Walk("use_declaration", func(d *sitter.Node) error {
		addUses(uses, &open, d.ChildByFieldName("argument"), "", source)
		return nil
	})
	return uses, open || includesFile(root, source)
}

// includesFile reports a file-level `include!(...)`, which pastes another
// file's items in: like a glob, it can define any bare name.
func includesFile(root *sitter.Node, source []byte) bool {
	for i := uint(0); i < root.NamedChildCount(); i++ {
		c := root.NamedChild(i)
		if c.Kind() == "expression_statement" && c.NamedChildCount() > 0 {
			c = c.NamedChild(0)
		}
		if c.Kind() == "macro_invocation" && extract.Text(c.ChildByFieldName("macro"), source) == "include" {
			return true
		}
	}
	return false
}

// addUses records the names one use tree binds, under prefix (the path of
// the enclosing `a::b::{...}` group), and sets open for a glob that reaches
// the file's own bare calls.
func addUses(uses useTable, open *bool, n *sitter.Node, prefix string, source []byte) {
	if n == nil {
		return
	}
	switch n.Kind() {
	case "identifier", "scoped_identifier":
		path := joinPath(prefix, extract.Text(n, source))
		uses[lastSegment(path)] = path
	case "self": // `a::b::{self}` binds b
		if prefix != "" {
			uses[lastSegment(prefix)] = prefix
		}
	case "use_as_clause":
		path := joinPath(prefix, extract.Text(n.ChildByFieldName("path"), source))
		uses[extract.Text(n.ChildByFieldName("alias"), source)] = path
	case "use_wildcard":
		*open = *open || !inInlineModule(n)
	case "scoped_use_list":
		inner := joinPath(prefix, extract.Text(n.ChildByFieldName("path"), source))
		addUses(uses, open, n.ChildByFieldName("list"), inner, source)
	case "use_list":
		for i := uint(0); i < n.NamedChildCount(); i++ {
			addUses(uses, open, n.NamedChild(i), prefix, source)
		}
	}
}

// inInlineModule reports whether a node sits inside an inline `mod x { }`.
// A glob there reaches only that module, whose bare calls callPath never
// annotates; one in a function body reaches that function, whose are.
func inInlineModule(n *sitter.Node) bool {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Kind() == "mod_item" {
			return true
		}
	}
	return false
}

func joinPath(prefix, rest string) string {
	if prefix == "" {
		return rest
	}
	return prefix + "::" + rest
}

func lastSegment(path string) string {
	if i := strings.LastIndex(path, "::"); i >= 0 {
		return path[i+len("::"):]
	}
	return path
}

// importPath returns the full path a call target names through the file's
// `use` table, or the target itself when it is a path written out
// (`crate::a::f`, `other_crate::a::f`); "" for a bare name not imported.
// `Rooms::create` under `use crate::service::RoomService as Rooms` gives
// "crate::service::RoomService::create".
func (w *walker) importPath(target string) string {
	head, rest, scoped := strings.Cut(target, "::")
	path, ok := w.uses[head]
	if !ok {
		if scoped {
			return target
		}
		return ""
	}
	if scoped {
		return path + "::" + rest
	}
	return path
}

// callPath is importPath for a call site: a bare name the file does not
// import is its own module's item, so module-level code (a top-level function
// or a method of a top-level impl) gives it self::name. Inside an inline
// module the name may be that module's, which the resolver's module tree does
// not model, so it gets no path.
func (w *walker) callPath(target, source, implType string, bare bool) string {
	if p := w.importPath(target); p != "" || !bare || w.openScope {
		return p
	}
	depth := strings.Count(source, "::")
	if (implType == "" && depth == 0) || (implType != "" && depth == 1) {
		return "self::" + target
	}
	return ""
}

// unwitnessed reports a call that must not be emitted: a common name on an
// untyped receiver (clause 2), or an associated call on a std type the repo
// cannot define (`String::new()` would otherwise bind some repo `new`).
func (w *walker) unwitnessed(fn *sitter.Node, target string, typed bool) bool {
	switch fn.Kind() {
	case "field_expression":
		recv := fn.ChildByFieldName("value")
		return !typed && recv.Kind() != "self" && rustCommonNames[extract.Text(fn.ChildByFieldName("field"), w.source)]
	case "scoped_identifier":
		head, _, _ := strings.Cut(target, "::")
		_, imported := w.uses[head]
		return rustStdTypes[head] && !imported
	}
	return false
}
