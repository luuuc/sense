package kotlin

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// HarvestsMentions reports that the walker streams Kotlin's broad mention
// set, so the scan records `kotlin` as harvested and the dead-code soundness
// gate can prove a private function's name unmentioned. Without it every
// Kotlin symbol fails closed (core_no_harvest).
func (Extractor) HarvestsMentions() bool { return true }

// emitMentions streams every identifier the file writes, except a
// declaration's own name: a call the resolver could not bind (`::double`,
// `a over b`, a call from an init block) still names its target, which keeps
// that target out of `dead`. The grammar has no name field, so the skip uses
// declNameNode, the identifier both passes name a symbol by.
func emitMentions(root *sitter.Node, source []byte, emit extract.Emitter) error {
	me, ok := emit.(extract.MentionEmitter)
	if !ok {
		return nil
	}
	spec := extract.MentionWalkSpec{
		NameOf: map[string]func(*sitter.Node, []byte) string{
			"simple_identifier": extract.Text,
			"type_identifier":   extract.Text,
		},
		SkipDefinitionName: isDefinitionName,
	}
	for _, name := range extract.HarvestMentions(root, source, spec) {
		if err := me.MentionName(name); err != nil {
			return err
		}
	}
	return nil
}

// isDefinitionName reports whether n is the name of the class, object or
// function that holds it.
func isDefinitionName(n *sitter.Node) bool {
	p := n.Parent()
	if p == nil || (!isClass(p.Kind()) && p.Kind() != "function_declaration") {
		return false
	}
	id := declNameNode(p)
	return id != nil && id.Equals(*n)
}
