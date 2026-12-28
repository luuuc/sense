// Package svelte reads .svelte files: which parts are script, which are
// expressions, and which tags are components. The script itself is TypeScript,
// so tsjs reads it (tsjs/component.go).
//
// The markup gives three things: component tags, event handlers, and what the
// expressions in `{}` call or name. Slots, snippets, styles and what a value
// holds are not followed.
package svelte

import (
	"regexp"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/extract/markup"
	"github.com/luuuc/sense/internal/extract/tsjs"
)

// Extractor is the Svelte implementation of extract.Extractor and
// extract.RawExtractor.
type Extractor struct{}

func (Extractor) Grammar() *sitter.Language { return nil }
func (Extractor) Language() string          { return "svelte" }
func (Extractor) Extensions() []string      { return []string{".svelte"} }
func (Extractor) Tier() extract.Tier        { return extract.TierFull }

// HarvestsMentions reports that the script and the template stream the names
// they mention, as every TypeScript file does.
func (Extractor) HarvestsMentions() bool { return true }

// Extract ignores the tree: a .svelte file is read from its bytes.
func (e Extractor) Extract(_ *sitter.Tree, source []byte, filePath string, emit extract.Emitter) error {
	return e.ExtractRaw(source, filePath, emit)
}

// ExtractRaw reads the file and hands its parts to tsjs.
func (Extractor) ExtractRaw(source []byte, filePath string, emit extract.Emitter) error {
	doc := markup.Scan(source, true)
	c := tsjs.Component{Source: source, Path: filePath, Dollar: true}
	for _, s := range doc.Scripts {
		c.Scripts = append(c.Scripts, s.Body)
	}
	for _, t := range doc.Text {
		c.Expressions = append(c.Expressions, expressions(source, t, false)...)
	}
	for _, tag := range doc.Tags {
		if first := tag.Name[0]; first >= 'A' && first <= 'Z' {
			c.Tags = append(c.Tags, tsjs.ComponentTag{Name: tag.Name, At: tag.At})
		}
		for _, a := range tag.Attrs {
			c.Expressions = append(c.Expressions, expressions(source, a.Value, isHandler(a.Name))...)
			c.Expressions = append(c.Expressions, directive(a)...)
		}
	}
	return tsjs.ExtractComponent(c, emit)
}

func init() { extract.Register(Extractor{}) }

// isHandler reports an attribute that runs its value on an event: `on:click`
// on an element or a component, `onclick` in Svelte 5.
func isHandler(name string) bool {
	rest, ok := strings.CutPrefix(name, "on")
	return ok && rest != "" && strings.ToLower(rest) == rest
}

// directive returns the name in a directive: the function `use:tooltip` runs, or
// the value `bind:open` is short for.
func directive(a markup.Attr) []tsjs.Expression {
	kind, name, _ := strings.Cut(a.Name, ":")
	runs := false
	switch kind {
	case "use", "transition", "in", "out", "animate":
		runs = true
	case "bind", "class", "style":
		if a.Value.Start != 0 {
			return nil // the value says it
		}
	default:
		return nil
	}
	name, _, _ = strings.Cut(name, "|")
	if name == "" {
		return nil
	}
	start := a.At + len(kind) + 1
	return []tsjs.Expression{{Span: markup.Span{Start: start, End: start + len(name)}, Handler: runs}}
}

// reBlock matches what a `{...}` says before its expression: `#if`, `:else if`,
// `@html`, `...`. A closing block and a snippet's name hold none.
var (
	reBlock = regexp.MustCompile(`^\s*(?:#(?:if|each|await|key)\b|:else if\b|@(?:html|render|const|attach)\b|\.\.\.)`)
	reNone  = regexp.MustCompile(`^\s*(?:[/:@#])`)
	// reAlias is where a block's expression ends and the names it gives start.
	reAlias = regexp.MustCompile(`\s(?:as|then|catch)\s`)
	// reKey is the key of an each block: `item (item.id)`.
	reKey = regexp.MustCompile(`(?s)\((.*)\)\s*$`)
)

// expressions returns the script expressions of each `{...}` in a span.
func expressions(src []byte, in markup.Span, handler bool) []tsjs.Expression {
	var out []tsjs.Expression
	for _, s := range markup.Braced(src, in) {
		text := s.Text(src)
		block := reBlock.FindString(text)
		if block == "" && reNone.MatchString(text) {
			continue
		}
		s.Start += len(block)
		parts := []markup.Span{s}
		if name := strings.TrimSpace(block); name == "#each" || name == "#await" {
			parts = withoutAlias(src, s)
		}
		for _, p := range parts {
			out = append(out, tsjs.Expression{Span: p, Handler: handler})
		}
	}
	return out
}

// withoutAlias returns what `items as item (item.id)` reads: the value before
// the names it gives, and the key after them.
func withoutAlias(src []byte, s markup.Span) []markup.Span {
	cuts := reAlias.FindAllStringIndex(s.Text(src), -1)
	if cuts == nil {
		return []markup.Span{s}
	}
	last := cuts[len(cuts)-1]
	given := markup.Span{Start: s.Start + last[1], End: s.End}
	parts := []markup.Span{{Start: s.Start, End: s.Start + last[0]}}
	if key := reKey.FindStringSubmatchIndex(given.Text(src)); key != nil {
		parts = append(parts, markup.Span{Start: given.Start + key[2], End: given.Start + key[3]})
	}
	return parts
}
