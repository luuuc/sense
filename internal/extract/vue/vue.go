// Package vue reads .vue files: which parts are script, which are expressions,
// and which tags are components. The script itself is TypeScript, so tsjs reads
// it (tsjs/component.go).
//
// The template gives three things: component tags, event handlers, and what the
// bound attributes, `{{ }}` and a style's `v-bind()` call or name. Options API
// methods, slots, custom directives and what a value holds are not followed.
package vue

import (
	"regexp"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/extract/markup"
	"github.com/luuuc/sense/internal/extract/tsjs"
)

// Extractor is the Vue implementation of extract.Extractor and
// extract.RawExtractor.
type Extractor struct{}

func (Extractor) Grammar() *sitter.Language { return nil }
func (Extractor) Language() string          { return "vue" }
func (Extractor) Extensions() []string      { return []string{".vue"} }
func (Extractor) Tier() extract.Tier        { return extract.TierFull }

// HarvestsMentions reports that the script and the template stream the names
// they mention, as every TypeScript file does.
func (Extractor) HarvestsMentions() bool { return true }

// Extract ignores the tree: a .vue file is read from its bytes.
func (e Extractor) Extract(_ *sitter.Tree, source []byte, filePath string, emit extract.Emitter) error {
	return e.ExtractRaw(source, filePath, emit)
}

// ExtractRaw reads the file and hands its parts to tsjs.
func (Extractor) ExtractRaw(source []byte, filePath string, emit extract.Emitter) error {
	doc := markup.Scan(source, false)
	c := tsjs.Component{Source: source, Path: filePath, Registered: true}
	for _, s := range doc.Scripts {
		c.Scripts = append(c.Scripts, s.Body)
	}
	for _, t := range doc.Text {
		c.Expressions = append(c.Expressions, interpolations(source, t)...)
	}
	for _, s := range doc.Styles {
		c.Expressions = append(c.Expressions, styleValues(source, s)...)
	}
	for _, tag := range doc.Tags {
		if name := componentName(tag.Name); name != "" {
			c.Tags = append(c.Tags, tsjs.ComponentTag{Name: name, At: tag.At})
		}
		for _, a := range tag.Attrs {
			c.Expressions = append(c.Expressions, bound(source, a)...)
		}
	}
	return tsjs.ExtractComponent(c, emit)
}

func init() { extract.Register(Extractor{}) }

// componentName returns the name a tag's component has in the script, or "" for
// an HTML element: `MkButton` and `mk-button` are the same component.
func componentName(tag string) string {
	if first := tag[0]; first >= 'A' && first <= 'Z' || strings.Contains(tag, "-") {
		return tsjs.PascalCase(tag)
	}
	return ""
}

// interpolations returns the expression of each `{{ }}` in a text.
func interpolations(src []byte, in markup.Span) []tsjs.Expression {
	var out []tsjs.Expression
	for _, s := range markup.Braced(src, in) {
		if text := s.Text(src); strings.HasPrefix(text, "{") && strings.HasSuffix(text, "}") {
			out = append(out, tsjs.Expression{Span: markup.Span{Start: s.Start + 1, End: s.End - 1}})
		}
	}
	return out
}

// reStyle matches the script value a style reads: `v-bind(gap)`, `v-bind("a.b")`.
var reStyle = regexp.MustCompile(`v-bind\(\s*(?:"([^"\n]*)"|'([^'\n]*)'|([^)"'\n]*))\s*\)`)

func styleValues(src []byte, in markup.Span) []tsjs.Expression {
	var out []tsjs.Expression
	for _, m := range reStyle.FindAllStringSubmatchIndex(in.Text(src), -1) {
		for g := 2; g < len(m); g += 2 {
			if m[g] >= 0 {
				out = append(out, tsjs.Expression{Span: markup.Span{Start: in.Start + m[g], End: in.Start + m[g+1]}})
			}
		}
	}
	return out
}

// reFor is where the names a v-for gives end and its value starts.
var reFor = regexp.MustCompile(`\s(?:in|of)\s`)

// bound returns the expressions an attribute holds: its value, and an argument in
// brackets (`:[name]="value"`).
func bound(src []byte, a markup.Attr) []tsjs.Expression {
	out := held(src, a)
	open, end := strings.IndexByte(a.Name, '['), strings.IndexByte(a.Name, ']')
	if len(out) > 0 && open >= 0 && end > open {
		out = append(out, tsjs.Expression{Span: markup.Span{Start: a.At + open + 1, End: a.At + end}})
	}
	return out
}

// held returns the expression in an attribute's value. A plain attribute holds
// text, but for `ref`, which names the variable that gets the element. A slot's
// value holds the names it gives.
func held(src []byte, a markup.Attr) []tsjs.Expression {
	value := a.Value
	kind, argument, _ := strings.Cut(a.Name, ":")
	switch {
	case strings.HasPrefix(a.Name, "@"), kind == "v-on":
		return []tsjs.Expression{{Span: value, Handler: true}}
	case kind == "ref":
		return []tsjs.Expression{{Span: value}}
	case kind == "v-slot":
		return nil
	case kind == "v-for":
		cut := reFor.FindStringIndex(value.Text(src))
		if cut == nil {
			return nil
		}
		value.Start += cut[1]
	case kind == "" || kind == "v-bind":
		if value.Start == 0 { // `:user` is short for `:user="user"`
			name, _, _ := strings.Cut(argument, ".")
			if name == "" {
				return nil
			}
			value.Start = a.At + len(kind) + 1
			value.End = value.Start + len(name)
		}
	case !strings.HasPrefix(kind, "v-"):
		return nil
	}
	return []tsjs.Expression{{Span: value}}
}
