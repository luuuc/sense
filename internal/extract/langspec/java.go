package langspec

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/extract/java"
	"github.com/luuuc/sense/internal/grammars"
)

// javaExtractor is the registered Java extractor: the table-driven generic
// pass for symbols, inheritance, imports, visibility, annotations and
// mentions, then the dedicated Java walker (internal/extract/java) for what
// no table describes: the holder edge a field declares, and a call through a
// typed receiver carrying that type. The spec below declares no CallTypes: a
// call has exactly one owner, the walker.
type javaExtractor struct{ *genericExtractor }

func (e javaExtractor) Extract(tree *sitter.Tree, source []byte, path string, emit extract.Emitter) error {
	if tree == nil {
		return nil
	}
	emit = extract.ScopedEmitter(emit, "", java.Imports(tree.RootNode(), source))
	if err := e.genericExtractor.Extract(tree, source, path, emit); err != nil {
		return err
	}
	return java.Walk(tree.RootNode(), source, emit)
}

func init() {
	extract.Register(javaExtractor{newGeneric(langSpec{
		Name:      "java",
		Exts:      []string{".java"},
		Grammar:   grammars.Java(),
		Tier:      extract.TierStandard,
		Separator: ".",

		FuncTypes:   []string{"method_declaration", "constructor_declaration"},
		ClassTypes:  []string{"class_declaration", "interface_declaration", "enum_declaration", "record_declaration"},
		ImportTypes: []string{"import_declaration"},

		InheritFields: []string{"superclass", "interfaces"},
		InheritKinds:  []string{"extends_interfaces"}, // `interface A extends B`

		NameField: "name",

		VisibilityFn:    javaVisibility,
		AnnotationKinds: []string{"marker_annotation", "annotation"},
		// Java is the one langspec language with a real-world benchmark repo
		// (javalin), so it harvests mentions and its file-local symbols may earn
		// `dead` (gated by the per-language decision in the langspec voice).
		MentionKinds: []string{"identifier", "type_identifier"},
	})})
}
