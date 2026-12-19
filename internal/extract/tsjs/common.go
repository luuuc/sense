package tsjs

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// tsCommonNames is TS/JS's common-name set for the receiver/confidence law's
// clause 2 (decision 0003): a call on an untyped receiver to one of these
// names is not emitted, because a match by name alone is overwhelmingly
// false. They are the Array/Map/Promise builtins, logger methods and ORM verbs
// every TS codebase calls constantly (`items.push()`, `logger.info()`,
// `this.prisma.user.findMany()`), the top of amplication's 0.3 layer.
// Per-language data owned by this package, never shared across languages.
var tsCommonNames = map[string]bool{
	"add": true, "catch": true, "concat": true, "count": true, "create": true,
	"debug": true, "delete": true, "emit": true, "entries": true, "error": true,
	"filter": true, "finally": true, "find": true, "findFirst": true,
	"findMany": true, "findOne": true, "findUnique": true, "forEach": true,
	"get": true, "has": true, "includes": true, "info": true, "join": true,
	"keys": true, "log": true, "map": true, "next": true, "on": true,
	"parse": true, "pipe": true, "pop": true, "push": true, "reduce": true,
	"remove": true, "replace": true, "save": true, "send": true, "set": true,
	"slice": true, "some": true, "sort": true, "split": true, "subscribe": true,
	"then": true, "toString": true, "trim": true, "update": true, "upsert": true,
	"values": true, "warn": true,
}

// tsGlobals are the JS runtime's global objects and constructors. A call on
// one has no symbol in the repo to bind, so the only thing a leaf fallback can
// produce is a same-named repo function: `Date.now()` landing on some `now`,
// or `new Error()` on a story that exports `Error`.
var tsGlobals = map[string]bool{
	"Array": true, "Buffer": true, "Date": true, "Error": true, "JSON": true,
	"Map": true, "Math": true, "Number": true, "Object": true, "Promise": true,
	"Reflect": true, "RegExp": true, "Set": true, "String": true, "Symbol": true,
	"URL": true, "WeakMap": true, "WeakSet": true,
}

// repoType returns a written type name, or "" for a JS built-in the file does
// not import: that names the runtime, never a class to hold or call.
func (w *walker) repoType(name string) string {
	if _, imported := w.imports[name]; tsGlobals[name] && !imported {
		return ""
	}
	return name
}

// unwitnessedCall reports a member call with no witness for its receiver that
// must not be emitted: a call on a JS global, or a common name on an untyped
// receiver. An imported receiver is a witness (the import-path lane binds it).
func (w *walker) unwitnessedCall(member *sitter.Node, conf float64) bool {
	head, _, _ := strings.Cut(strings.TrimPrefix(extract.Text(member, w.source), "this."), ".")
	if _, imported := w.imports[head]; imported {
		return false
	}
	obj := member.ChildByFieldName("object")
	if obj != nil && obj.Kind() == "identifier" && tsGlobals[head] {
		return true
	}
	if conf > extract.ConfidenceUnresolved {
		return false
	}
	_, ok := extract.BareNameEdge(extract.Text(member.ChildByFieldName("property"), w.source), tsCommonNames)
	return !ok
}
