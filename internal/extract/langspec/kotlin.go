package langspec

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/extract/kotlin"
	"github.com/luuuc/sense/internal/grammars"
)

// kotlinExtractor is the registered Kotlin extractor: the table-driven
// generic pass for symbols, base lists, imports, visibility and annotations,
// then the dedicated Kotlin walker (internal/extract/kotlin) for the shapes
// no table describes: the holder edge a property declares, and a call
// through a typed receiver carrying that type.
//
// The composition lives in Kotlin's own spec file, as C#'s does. The spec
// below declares no CallTypes: a call has exactly one owner, the walker. Both
// passes scope a top-level extension function under the type it extends
// (kotlin.ExtensionReceiver), so the symbol and its calls agree.
type kotlinExtractor struct {
	generic extract.Extractor
	walker  kotlin.Extractor
}

func (e kotlinExtractor) Grammar() *sitter.Language { return e.generic.Grammar() }
func (e kotlinExtractor) Language() string          { return e.generic.Language() }
func (e kotlinExtractor) Extensions() []string      { return e.generic.Extensions() }
func (e kotlinExtractor) Tier() extract.Tier        { return e.generic.Tier() }

// HarvestsMentions forwards the walker's answer: the walker harvests
// Kotlin's mentions (the generic pass's field-based definition skip cannot
// read this grammar's names). The scan reaches it through a type assertion
// (scan.markHarvested), so the wrapper must implement it or the harvest is
// never recorded.
func (e kotlinExtractor) HarvestsMentions() bool { return e.walker.HarvestsMentions() }

// Extract runs the generic pass, then the walker, both through the file's
// scope (kotlin.Scope): its package qualifies what they emit, and every edge
// carries its imports for the resolver's Kotlin lane.
func (e kotlinExtractor) Extract(tree *sitter.Tree, source []byte, path string, emit extract.Emitter) error {
	if tree != nil {
		emit = kotlin.FileScope(tree.RootNode(), source).Emitter(emit)
	}
	if err := e.generic.Extract(tree, source, path, emit); err != nil {
		return err
	}
	return e.walker.Extract(tree, source, path, emit)
}

func init() {
	extract.Register(kotlinExtractor{generic: New(langSpec{
		Name:      "kotlin",
		Exts:      []string{".kt", ".kts"},
		Grammar:   grammars.Kotlin(),
		Tier:      extract.TierStandard,
		Separator: ".",

		FuncTypes:   []string{"function_declaration"},
		ClassTypes:  []string{"class_declaration", "object_declaration"},
		ImportTypes: []string{"import_header"},

		InheritKinds: []string{"delegation_specifier"},

		NameField:  "name",
		ReceiverFn: kotlin.ExtensionReceiver,
		KindFn:     kotlin.DeclKind,

		VisibilityFn:    kotlinVisibility,
		AnnotationKinds: []string{"annotation"},
	})})
}
