// Package angular reads the templates of Angular components that stand in a file
// of their own, `cart.component.html`. The class beside it is TypeScript, and so
// is a template written inside it: tsjs reads both (tsjs/angular.go).
//
// A template is no symbol anyone looks for, so it is a synthetic one,
// ng-template:<path>: its component calls it, and it calls the members and
// components it uses. The resolver finds the component of a name
// (resolve/angular.go).
package angular

import (
	"regexp"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// Extension ends the name of every template file that is read. Other HTML files
// are not Angular's, or say nothing of it in their name.
const Extension = ".component.html"

// Extractor implements extract.Extractor and extract.RawExtractor.
type Extractor struct{}

// Grammar returns nil: a template is scanned, not parsed.
func (Extractor) Grammar() *sitter.Language { return nil }

// Language returns the language key of a template file.
func (Extractor) Language() string { return "angular" }

// Extensions returns the file extensions this extractor claims.
func (Extractor) Extensions() []string { return []string{Extension} }

// Tier reports the support tier.
func (Extractor) Tier() extract.Tier { return extract.TierFull }

// HarvestsMentions reports that a template streams the names it writes, so a
// member it alone uses is not called dead.
func (Extractor) HarvestsMentions() bool { return true }

// Extract ignores the tree.
func (e Extractor) Extract(_ *sitter.Tree, source []byte, filePath string, emit extract.Emitter) error {
	return e.ExtractRaw(source, filePath, emit)
}

var reWord = regexp.MustCompile(`[\p{L}_$][\p{L}\p{N}_$]*`)

// ExtractRaw emits the template and an edge for each thing it uses.
func (Extractor) ExtractRaw(source []byte, filePath string, emit extract.Emitter) error {
	qualified := extract.PrefixNgTemplate + filePath
	if err := emit.Symbol(extract.EmittedSymbol{
		Name: filePath, Qualified: qualified, Kind: model.KindConstant, Visibility: "public",
		LineStart: 1, LineEnd: 1,
	}); err != nil {
		return err
	}
	for _, u := range ReadTemplate(source) {
		if err := emit.Edge(u.Edge(qualified, "", 0)); err != nil {
			return err
		}
	}
	if me, ok := emit.(extract.MentionEmitter); ok {
		for _, name := range reWord.FindAllString(string(source), -1) {
			if err := me.MentionName(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// Edge is the edge from source to what is used. class is the component's when
// it is known, and firstLine what to add to the line.
func (u Use) Edge(source, class string, firstLine int) extract.EmittedEdge {
	e := extract.EmittedEdge{SourceQualified: source, TargetQualified: u.Name, Kind: model.EdgeReferences, Confidence: extract.ConfidenceStatic}
	switch {
	case u.Selector:
		e.TargetQualified, e.Kind = extract.PrefixNgSelector+u.Name, model.EdgeCalls
	case class != "":
		e.TargetQualified = class + "." + u.Name
	}
	if u.Called {
		e.Kind = model.EdgeCalls
	}
	line := firstLine + u.Line
	e.Line = &line
	return e
}

func init() { extract.Register(Extractor{}) }
