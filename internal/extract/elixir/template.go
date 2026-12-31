package elixir

import (
	"bytes"
	"path"
	"regexp"
	"sort"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/extract/markup"
	"github.com/luuuc/sense/internal/grammars"
	"github.com/luuuc/sense/internal/model"
)

// template.go reads the Elixir inside a template: a `.eex` or `.heex` file, or
// a `~H` block in a module. There is no grammar for the markup. Everything but
// the code is blanked out, byte for byte, and what is left is Elixir:
//
//	<%= if @open do %><.badge kind={kind(@order)} /><% end %>
//	    if @open do                 kind(@order)         end
//
// A template file is a symbol of its own. The names it writes are read with the
// aliases and imports of the module that owns it, which is another file, so
// they go out as written and the resolver reads them (resolve/elixir.go).

// TemplateExtractor implements extract.Extractor and extract.RawExtractor for
// the template files of Phoenix.
type TemplateExtractor struct{}

// Grammar returns nil: the file is not Elixir until its markup is blanked.
func (TemplateExtractor) Grammar() *sitter.Language { return nil }

// Language returns the language key of a template file.
func (TemplateExtractor) Language() string { return "eex" }

// Extensions returns the file extensions this extractor claims.
func (TemplateExtractor) Extensions() []string { return []string{".eex", ".heex", ".leex"} }

// Tier reports the support tier.
func (TemplateExtractor) Tier() extract.Tier { return extract.TierStandard }

// Extract ignores the tree.
func (e TemplateExtractor) Extract(_ *sitter.Tree, source []byte, filePath string, emit extract.Emitter) error {
	return e.ExtractRaw(source, filePath, emit)
}

// ExtractRaw emits the template and an edge for each thing it calls.
func (TemplateExtractor) ExtractRaw(source []byte, filePath string, emit extract.Emitter) error {
	qualified := extract.PrefixPhoenixTemplate + strings.TrimSuffix(filePath, path.Ext(filePath))
	w := newWalker(nil, filePath)
	w.symbols = []extract.EmittedSymbol{{
		Name: path.Base(qualified), Qualified: qualified, Kind: model.KindFunction, Visibility: "public",
		LineStart: 1, LineEnd: bytes.Count(source, []byte("\n")) + 1,
	}}
	w.embedded(source, 0, source, strings.HasSuffix(filePath, ".heex"), body{source: qualified, mod: newModule("")})
	return w.flush(emit)
}

func init() { extract.Register(TemplateExtractor{}) }

// tag finds a component written as a tag: `<.badge` or `<Shop.Badge.small`.
var tag = regexp.MustCompile(`<((?:[A-Z]\w*\.)*)\.?([a-z_]\w*[?!]?)`)

// embedded emits what a template calls from b. It stands at byte base of
// file, whose lines the edges are given on. heex has `{...}` and component
// tags as well.
func (w *walker) embedded(template []byte, base int, file []byte, heex bool, b body) {
	sub := newWalker(elixirOf(template, heex), w.path)
	sub.base, sub.lineStarts = base, lineStarts(file)
	parser := sitter.NewParser()
	defer parser.Close()
	_ = parser.SetLanguage(grammars.Elixir())
	tree := parser.Parse(sub.source, nil)
	if tree == nil {
		return
	}
	defer tree.Close()
	sub.scan(tree.RootNode(), b, false)
	if heex {
		for _, m := range tag.FindAllSubmatchIndex(template, -1) {
			if m[0]+1 == m[4] {
				continue // `<div`: no dot
			}
			name := string(template[m[4]:m[5]])
			if module := strings.TrimSuffix(string(template[m[2]:m[3]]), "."); module != "" {
				name = b.mod.Expand(module) + "." + name
			}
			sub.edgeAt(m[0], b.source, name, model.EdgeCalls)
		}
	}
	w.edges = append(w.edges, sub.edges...)
}

// elixirOf returns the template with everything but its Elixir blanked out.
// Each piece of code ends in a new line, as it does once EEx has compiled it;
// lines are counted on the file, not on this.
func elixirOf(template []byte, heex bool) []byte {
	out := bytes.Repeat([]byte(" "), len(template))
	keep := func(from, end int) {
		copy(out[from:end], template[from:end])
		out[end] = '\n'
	}
	raw := -1 // the end of a <script> or <style>, whose braces are not Elixir
	for i := 0; i < len(template); i++ {
		rest := template[i:]
		switch {
		case bytes.HasPrefix(rest, []byte("<%")):
			end := bytes.Index(rest[2:], []byte("%>")) + 2
			if end < 2 {
				return out
			}
			if skip, isCode := codeStart(rest[2:end]); isCode {
				keep(i+2+skip, i+end)
			}
			i += end + 1
		case heex && i > raw && (bytes.HasPrefix(rest, []byte("<script")) || bytes.HasPrefix(rest, []byte("<style"))):
			raw = len(template)
			if end := bytes.Index(rest, []byte("</s")); end >= 0 {
				raw = i + end
			}
		case heex && i > raw && template[i] == '{':
			if end := markup.Closing(template, i); end > 0 {
				keep(i+1, end)
				i = end
			}
		}
	}
	return out
}

// codeStart returns how long the marker of a `<% %>` tag is, as in `<%=`, and
// false for a comment or a quoted tag, which hold no code.
func codeStart(inside []byte) (marker int, isCode bool) {
	if len(inside) == 0 {
		return 0, true
	}
	switch inside[0] {
	case '#', '%':
		return 0, false
	case '=', '|', '/':
		return 1, true
	}
	return 0, true
}

// lineStarts returns the byte each line of a file starts at.
func lineStarts(file []byte) []int {
	starts := []int{0}
	for i, c := range file {
		if c == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// lineOf returns the line of the file that byte at of the template is on.
func (w *walker) lineOf(at int) int {
	return sort.SearchInts(w.lineStarts, w.base+at+1)
}
