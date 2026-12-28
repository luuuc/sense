package resolve

import (
	"strings"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// angular.go binds what an Angular template uses. A tag is the component whose
// selector has its name. Any other name is a member of the template's component,
// a class of the TypeScript file beside it or of one that class extends.

// resolveAngular resolves the edges to a selector, and every edge of a template
// file. No other lane sees one.
func (ix *Index) resolveAngular(req Request) (r Result, ok, handled bool) {
	template := ix.fileLang[req.SourceFileID] == "angular"
	selector := strings.HasPrefix(req.Target, extract.PrefixNgSelector)
	if !template && !selector {
		return Result{}, false, false
	}
	file := req.SourceFileID
	if template {
		name := strings.TrimPrefix(req.SourceQualified, extract.PrefixNgTemplate)
		if file, ok = ix.tsFiles[strings.TrimSuffix(name, ".html")+".ts"]; !ok {
			return Result{}, false, true // its component is gone
		}
	}
	if selector {
		r, ok = ix.nearestSelector(req)
	} else {
		r, ok = ix.angularMember(file, req)
	}
	return r, ok, true
}

// angularMember returns the member a template names: of a class in the file of
// its component, or of one that class extends.
func (ix *Index) angularMember(file int64, req Request) (Result, bool) {
	for _, class := range ix.angularClasses[file] {
		name := class + "." + req.Target
		own := ix.tsDefinitions(file, name)
		if len(own) == 0 {
			own = ix.tsInherited(file, name)
		}
		if len(own) > 0 {
			return pickBest(own, req.SourceFileID, req.BaseConfidence), true
		}
	}
	return Result{}, false
}

// addAngularClass notes a class of a component file.
func (ix *Index) addAngularClass(r model.SymbolRef) {
	if r.Kind == model.KindClass && strings.HasSuffix(r.Path, ".component.ts") && !strings.Contains(r.Qualified, ".") {
		ix.angularClasses[r.FileID] = append(ix.angularClasses[r.FileID], r.Qualified)
	}
}

// nearestSelector returns the class that has a selector. The apps of one repo
// may each have their own `app-header`: the one that shares most folders with
// the template is meant, and none when two are as near.
func (ix *Index) nearestSelector(req Request) (Result, bool) {
	var best model.SymbolRef
	from, nearest, tied := ix.fileDir[req.SourceFileID], -1, false
	for _, s := range ix.byQualified[req.Target] {
		switch n := sharedFolders(from, ix.fileDir[s.FileID]); {
		case n > nearest:
			best, nearest, tied = s, n, false
		case n == nearest:
			tied = true
		}
	}
	if nearest < 0 || tied {
		return Result{}, false
	}
	class := ix.tsDefinitions(best.FileID, best.Receiver)
	if len(class) == 0 {
		return Result{}, false
	}
	return pickBest(class, req.SourceFileID, req.BaseConfidence), true
}

func sharedFolders(a, b string) int {
	x, y := strings.Split(a, "/"), strings.Split(b, "/")
	n := 0
	for n < len(x) && n < len(y) && x[n] == y[n] {
		n++
	}
	return n
}
