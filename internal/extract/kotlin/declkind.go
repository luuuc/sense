package kotlin

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/model"
)

// DeclKind returns KindInterface for an `interface` (or `fun interface`)
// declaration, which this grammar parses as a class_declaration, and "" for
// anything else, leaving the generic pass's kind. Blast's interface dispatch
// keys on that kind: a Kotlin interface indexed as a class never reaches the
// classes implementing it.
func DeclKind(n *sitter.Node) model.SymbolKind {
	for i := uint(0); i < n.ChildCount(); i++ {
		if n.Child(i).Kind() == "interface" {
			return model.KindInterface
		}
	}
	return ""
}
