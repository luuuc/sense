package resolve

import (
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// component.go keeps component files (.svelte, .vue) apart from the name-keyed lanes.
// Each is named after its file, so there is an `Error`, a `Map` and a `Users`,
// but only an import or the file itself can reach one. Its names must neither
// catch a bare `Error` nor make the receiver of `Users.find()` look known.

// componentFiles holds the symbols of component files.
type componentFiles struct {
	names       map[int64]string // by file, the name of its component
	byQualified map[string][]model.SymbolRef
}

func isComponentLanguage(lang string) bool { return lang == "svelte" || lang == "vue" }

func (c componentFiles) add(r model.SymbolRef) {
	c.byQualified[r.Qualified] = append(c.byQualified[r.Qualified], r)
	if !strings.Contains(r.Qualified, ".") {
		c.names[r.FileID] = r.Qualified
	}
}

// reachable returns the component symbols an edge can mean by a name: those of
// its own file, or any when it says where it imported the name from.
func (c componentFiles) reachable(name string, req Request) []model.SymbolRef {
	if req.TargetImportPath != "" {
		return c.byQualified[name]
	}
	return slices.DeleteFunc(slices.Clone(c.byQualified[name]), func(r model.SymbolRef) bool { return r.FileID != req.SourceFileID })
}

// inComponent returns what an imported name is in a component file: the member
// its script exports, or else the component, which a default import may call
// anything.
func (ix *Index) inComponent(fileID int64, name string) (string, bool) {
	component := ix.components.names[fileID]
	if component == "" {
		return "", false
	}
	if member := component + "." + name; len(ix.tsDefinitions(fileID, member)) > 0 {
		return member, true
	}
	return component, true
}

// resolveRegisteredComponent binds a tag to the one registration of its name. Two
// apps in a repo may each register a Button, and a tag does not say which is its
// own.
func (ix *Index) resolveRegisteredComponent(req Request) (r Result, ok, handled bool) {
	if !strings.HasPrefix(req.Target, extract.PrefixVueComponent) {
		return Result{}, false, false
	}
	found := filterByTestDirection(ix.byQualified[req.Target], ix.fileIsTest[req.SourceFileID], ix.fileIsTest)
	if len(found) != 1 {
		return Result{}, false, true
	}
	return Result{SymbolID: found[0].ID, Confidence: req.BaseConfidence}, true, true
}
