package grammars

import (
	ts_elixir "github.com/elixir-lang/tree-sitter-elixir/bindings/go"
	sitter "github.com/tree-sitter/go-tree-sitter"
)

// Elixir returns the tree-sitter Language for Elixir source. The v0.3.5
// tag declares another module path, so go.mod pins a later commit.
func Elixir() *sitter.Language { return sitter.NewLanguage(ts_elixir.Language()) }
