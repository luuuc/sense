package grammars

import (
	ts_swift "github.com/alex-pinkus/tree-sitter-swift/bindings/go"
	sitter "github.com/tree-sitter/go-tree-sitter"
)

// Swift returns the tree-sitter Language for Swift source. Upstream commits
// the generated parser.c only on its *-with-generated-files tags: bump to one
// of those, never to @latest. Its binding test imports a module that does not
// exist, so plain `go mod tidy` fails; use `go mod tidy -e`.
func Swift() *sitter.Language { return sitter.NewLanguage(ts_swift.Language()) }
