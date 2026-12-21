package kotlin

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// ExtensionReceiver returns the type an extension function extends
// (`fun Order.total()` -> "Order"), reduced like any written type, or "" for
// a plain function. A builtin receiver (`fun String.slug()`) or one of the
// function's own type parameters (`fun <T> T.also2()`) names no repo type,
// so that extension stays a free function.
//
// A top-level extension is scoped under its receiver by both passes: the
// langspec spec reads it through ReceiverFn, the walker here.
func ExtensionReceiver(fn *sitter.Node, source []byte) string {
	recv := fn.ChildByFieldName("receiver")
	if recv == nil || recv.NamedChildCount() == 0 {
		return ""
	}
	name := typeName(recv.NamedChild(0), source)
	if isTypeParameter(fn, name, source) {
		return ""
	}
	return name
}

// isTypeParameter reports whether name is one of fn's declared type
// parameters (`<T, R : Any>`).
func isTypeParameter(fn *sitter.Node, name string, source []byte) bool {
	params := childOfKind(fn, "type_parameters")
	if params == nil {
		return false
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		if id := childOfKind(params.NamedChild(i), "type_identifier"); id != nil && extract.Text(id, source) == name {
			return true
		}
	}
	return false
}
