package kotlin

import (
	"unicode"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// kotlinCommonNames is Kotlin's common-name set for the receiver/confidence
// law's clause 2 (decision 0003): a call on an untyped receiver to one of
// these names is not emitted, because a match by name alone is
// overwhelmingly false. They are the scope functions, collection and string
// operations, logging verbs, Spring Data repository verbs and the standard
// library's infix functions every Kotlin codebase calls constantly. Per-language data owned by this package.
var kotlinCommonNames = map[string]bool{
	"add": true, "addAll": true, "all": true, "also": true, "any": true,
	"apply": true, "associate": true, "associateBy": true, "contains": true,
	"copy": true, "count": true, "debug": true, "delete": true,
	"deleteById": true, "equals": true, "error": true, "existsById": true,
	"filter": true, "filterNot": true, "find": true, "findAll": true,
	"findById": true, "first": true, "firstOrNull": true, "flatMap": true,
	"forEach": true, "format": true, "get": true, "getOrDefault": true,
	"getOrElse": true, "getOrNull": true, "groupBy": true, "hashCode": true,
	"info": true, "invoke": true, "isEmpty": true, "isNotEmpty": true,
	"joinToString": true, "last": true, "lastOrNull": true, "let": true,
	"lowercase": true, "map": true, "mapNotNull": true, "none": true,
	"orEmpty": true, "put": true, "remove": true, "replace": true, "run": true,
	"save": true, "saveAll": true, "set": true, "single": true,
	"sortedBy": true, "split": true, "startsWith": true, "substring": true,
	"sumOf": true, "takeIf": true, "toList": true, "toMap": true,
	"toMutableList": true, "toSet": true, "toString": true, "trim": true,
	"uppercase": true, "use": true, "warn": true, "with": true,
	// The standard library's infix functions (`a to b`, `0 until n`).
	"and": true, "downTo": true, "or": true, "shl": true, "shr": true,
	"step": true, "to": true, "until": true, "ushr": true, "xor": true,
	"zip": true,
}

// untypedReceiver reports whether a call's receiver gives no witness for its
// type: a local or parameter (`order.save()`, by Kotlin's camelCase
// convention), a chain rooted in one, `this.x` for an x the class does not
// declare, or a call result. `super.m()` and a PascalCase root
// (`OrderMath.round()`, an object or companion) keep the written text;
// `this.m()` never reaches here (callTarget makes it the bare `m()`).
func untypedReceiver(recv *sitter.Node, source []byte) bool {
	for recv != nil && recv.Kind() == "navigation_expression" {
		recv = recv.NamedChild(0)
	}
	if recv == nil {
		return false
	}
	switch recv.Kind() {
	case "super_expression":
		return false
	case "simple_identifier":
		name := extract.Text(recv, source)
		return name == "" || !unicode.IsUpper([]rune(name)[0])
	}
	return true
}

// IsCommonName reports whether name is in Kotlin's common-name set. The
// resolver's Kotlin lane reads it so its leaf fallback follows the same law.
func IsCommonName(name string) bool { return kotlinCommonNames[name] }

// defaultImports are the type names Kotlin's default imports (kotlin.*,
// kotlin.collections.*, kotlin.text.*, java.lang.*, ...) bring into every
// file. A written name that no enclosing class, import or package of the
// repo declares and that is one of these is the standard library's.
var defaultImports = map[string]bool{
	"Any": true, "Array": true, "ArrayList": true, "Boolean": true, "Byte": true,
	"Char": true, "CharSequence": true, "Collection": true, "Comparable": true,
	"Comparator": true, "Double": true, "Enum": true, "Error": true,
	"Exception": true, "Float": true, "HashMap": true, "HashSet": true,
	"IllegalArgumentException": true, "IllegalStateException": true, "Int": true,
	"Iterable": true, "Iterator": true, "Lazy": true, "LinkedHashMap": true,
	"List": true, "Long": true, "Map": true, "Math": true,
	"MutableCollection": true, "MutableList": true, "MutableMap": true,
	"MutableSet": true, "Nothing": true, "Number": true, "Object": true,
	"Pair": true, "Regex": true, "Result": true, "Runnable": true,
	"RuntimeException": true, "Sequence": true, "Set": true, "Short": true,
	"String": true, "StringBuilder": true, "System": true, "Thread": true,
	"Throwable": true, "Triple": true, "Unit": true,
}

// IsDefaultImport reports whether name is a type Kotlin's default imports
// provide.
func IsDefaultImport(name string) bool { return defaultImports[name] }
