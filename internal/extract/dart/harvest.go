package dart

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// HarvestsMentions reports that every Dart file streams the names it writes,
// so the dead-code gate can prove a name written nowhere.
func (Extractor) HarvestsMentions() bool { return true }

// MentionsInText lists every word of a file that is not indexed.
func (Extractor) MentionsInText(source []byte) []string {
	return wordsInText.FindAllString(string(source), -1)
}

var wordsInText = regexp.MustCompile(`[\p{L}_$][\p{L}\p{N}_$]*`)

// harvest streams what the resolver needs of the file, and the names it writes
// other than to declare them.
func (w *walker) harvest(root *sitter.Node) error {
	if he, ok := w.emit.(extract.DartHarvestEmitter); ok {
		if err := he.DartFile(w.file); err != nil {
			return err
		}
	}
	if le, ok := w.emit.(extract.LangspecHarvestEmitter); ok {
		if err := w.harvestRunUnnamed(root, le); err != nil {
			return err
		}
	}
	me, ok := w.emit.(extract.MentionEmitter)
	if !ok {
		return nil
	}
	names := Extractor{}.MentionsInText(w.source)
	if !root.HasError() {
		names = extract.HarvestMentions(root, w.source, extract.MentionWalkSpec{
			NameOf: map[string]func(*sitter.Node, []byte) string{
				"identifier": extract.Text, "type_identifier": extract.Text, "identifier_dollar_escaped": extract.Text,
			},
			SkipDefinitionName: isDefinitionName,
		})
	}
	for _, name := range names {
		if err := me.MentionName(name); err != nil {
			return err
		}
	}
	return nil
}

// harvestRunUnnamed streams what may run without its name being written: what an
// annotation hands to a tool or to the class above (`@override`), and the
// private names of a file whose other part a tool writes, `part 'cart.g.dart'`,
// as that part is often not in the repo.
func (w *walker) harvestRunUnnamed(root *sitter.Node, le extract.LangspecHarvestEmitter) error {
	generated := slices.ContainsFunc(w.file.Parts, func(p string) bool { return strings.Count(path.Base(p), ".") > 1 })
	for _, name := range slices.Sorted(maps.Keys(w.seen)) {
		name = name[strings.LastIndex(name, ".")+1:]
		if !generated || !strings.HasPrefix(name, "_") {
			continue
		}
		if err := le.LangspecAnnotatedName(name); err != nil {
			return err
		}
	}
	return extract.WalkNamedDescendants(root, "annotation", func(n *sitter.Node) error {
		switch p := n.Parent(); p.Kind() {
		case "class_definition", "mixin_declaration", "enum_declaration", "extension_type_declaration":
			return le.LangspecAnnotatedName(w.text(declaredName(p)))
		}
		decl := n.NextNamedSibling()
		for decl != nil && (decl.Kind() == "annotation" || decl.Kind() == "comment" || decl.Kind() == "documentation_comment") {
			decl = decl.NextNamedSibling()
		}
		if decl == nil {
			return nil
		}
		sig := signature(decl)
		if sig == nil && strings.HasSuffix(decl.Kind(), "_signature") {
			sig = decl // at the top of a file
		}
		if sig == nil || w.memberName(sig) == "" {
			return nil
		}
		return le.LangspecAnnotatedName(w.memberName(sig))
	})
}

// declaredName is the name of the type n declares, or nil.
func declaredName(n *sitter.Node) *sitter.Node {
	if name := n.ChildByFieldName("name"); name != nil {
		return name
	}
	return firstOf(n, "identifier") // a mixin
}

// definitions are the nodes whose own name declares a symbol.
var definitions = map[string]bool{
	"class_definition": true, "mixin_application_class": true, "mixin_declaration": true, "enum_declaration": true,
	"extension_type_declaration": true, "function_signature": true, "getter_signature": true, "setter_signature": true,
	"type_alias": true, "constructor_signature": true, "constant_constructor_signature": true, "factory_constructor_signature": true,
}

func isDefinitionName(n *sitter.Node) bool {
	p := n.Parent()
	if p == nil || !definitions[p.Kind()] {
		return false
	}
	switch p.Kind() {
	case "function_signature", "getter_signature", "setter_signature":
		return n.Kind() == "identifier" // not the return type
	case "type_alias", "mixin_declaration":
		return p.NamedChild(0).Equals(*n) || n.Kind() == "identifier"
	}
	return n.Kind() == "identifier"
}
