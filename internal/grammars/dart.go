package grammars

import (
	ts_dart "github.com/UserNobody14/tree-sitter-dart/bindings/go"
	sitter "github.com/tree-sitter/go-tree-sitter"
)

// Dart returns the tree-sitter Language for Dart source. Upstream has no
// releases, so go.mod pins a commit.
func Dart() *sitter.Language { return sitter.NewLanguage(ts_dart.Language()) }
