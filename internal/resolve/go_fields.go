package resolve

import (
	"path"
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/model"
)

// go_fields.go binds a Go call on a field. `h.store.Save()` comes with the
// chain "OrderHandler.store": the declared type of each field gives the next
// type, whose Save, or that of a type it embeds, is the target. A chain with an
// unknown step resolves by name as any other call.

// GoType is a Go type: the folder of its package and its name.
type GoType struct{ Dir, Name string }

// GoFieldType is the declared type of a field. The zero value is a field whose
// type is not known. ImportPath is empty when the type is of the package that
// declares the field.
type GoFieldType struct {
	Name, ImportPath string
	Embedded         bool
}

// WithGoFields attaches the fields of every Go type and returns the Index for
// chaining.
func (ix *Index) WithGoFields(fields map[GoType]map[string]GoFieldType) *Index {
	ix.goFields = fields
	return ix
}

// goPlace says where a Go type is.
type goPlace int

const (
	goUnknown goPlace = iota
	goInRepo
	goOutside // the standard library's, or a dependency's
)

// resolveGoChain resolves a call on a field. The type it ends on decides: a
// method it does not have is not looked for by name.
func (ix *Index) resolveGoChain(req *Request) (r Result, ok, handled bool) {
	if req.FieldChain == "" || !ix.IsGoFile(req.SourceFileID) {
		return Result{}, false, false
	}
	hops := strings.Split(req.FieldChain, ".")
	typ, place := ix.goTypeAt(ix.fileDir[req.SourceFileID], GoFieldType{Name: hops[0], ImportPath: req.TargetImportPath})
	req.TargetImportPath = "" // the first type's, not the target's
	for _, field := range hops[1:] {
		if place == goInRepo {
			typ, place = ix.goFieldOf(typ, field)
		}
	}
	if place != goInRepo {
		return Result{External: place == goOutside}, false, place == goOutside
	}
	method := req.Target[strings.LastIndex(req.Target, ".")+1:]
	var found []model.SymbolRef
	ix.goClimb(typ, func(t GoType) bool {
		found = append(found, ix.dirScopedCandidates(t.Dir, Request{
			SourceFileID: req.SourceFileID, TargetInPackage: t.Name + "." + method,
		})...)
		return len(found) > 0
	})
	if len(found) == 0 {
		return Result{}, false, true
	}
	return pickBest(found, req.SourceFileID, req.BaseConfidence), true, true
}

// resolveGoFuncValue resolves a name used as a value (extract/golang/
// func_values.go) if it is a function. Most are fields, constants and variables,
// and a function of the same name elsewhere is not meant: no guess is made.
func (ix *Index) resolveGoFuncValue(req Request) (r Result, ok, handled bool) {
	if req.Kind != model.EdgeReferences || !ix.IsGoFile(req.SourceFileID) || req.FieldChain == "" && req.TargetInPackage == "" {
		return Result{}, false, false
	}
	if req.FieldChain != "" {
		r, ok, _ = ix.resolveGoChain(&req)
		return r, ok, true
	}
	dir, place := ix.fileDir[req.SourceFileID], goInRepo
	if req.TargetImportPath != "" {
		dir, place = ix.goPackageDir(req.TargetImportPath)
	}
	if place != goInRepo {
		return Result{External: true}, false, true
	}
	found := slices.DeleteFunc(ix.dirScopedCandidates(dir, req), func(s model.SymbolRef) bool {
		return s.Kind != model.KindFunction && s.Kind != model.KindMethod
	})
	if len(found) == 0 {
		return Result{}, false, true
	}
	return pickBest(found, req.SourceFileID, req.BaseConfidence), true, true
}

// goFieldOf returns the type of a field of t, its own or that of a type it
// embeds.
func (ix *Index) goFieldOf(t GoType, name string) (typ GoType, place goPlace) {
	ix.goClimb(t, func(owner GoType) bool {
		f, has := ix.goFields[owner][name]
		if has {
			typ, place = ix.goTypeAt(owner.Dir, f)
		}
		return has
	})
	return typ, place
}

// goClimb visits t, then the types it embeds, nearest first, until visit
// reports that one has what is looked for. Go looks a member up the same way.
func (ix *Index) goClimb(t GoType, visit func(GoType) bool) {
	level, seen := []GoType{t}, map[GoType]bool{t: true}
	for len(level) > 0 {
		var next []GoType
		done := false
		for _, t := range level {
			done = visit(t) || done
			for _, f := range ix.goFields[t] {
				if e, place := ix.goTypeAt(t.Dir, f); f.Embedded && place == goInRepo && !seen[e] {
					seen[e] = true
					next = append(next, e)
				}
			}
		}
		if done {
			return
		}
		slices.SortFunc(next, func(a, b GoType) int { return strings.Compare(a.Dir+"\x00"+a.Name, b.Dir+"\x00"+b.Name) })
		level = next
	}
}

// goTypeAt places the type a file in dir writes as f.
func (ix *Index) goTypeAt(dir string, f GoFieldType) (GoType, goPlace) {
	if f.Name == "" {
		return GoType{}, goUnknown
	}
	if f.ImportPath == "" {
		return GoType{dir, f.Name}, goInRepo
	}
	dir, place := ix.goPackageDir(f.ImportPath)
	return GoType{dir, f.Name}, place
}

// goPackageDir returns the folder an import path names. Without a go.mod, or
// with two that claim the path, nothing says.
func (ix *Index) goPackageDir(importPath string) (string, goPlace) {
	if len(ix.goModules) == 0 {
		return "", goUnknown
	}
	for p := range ix.goAmbiguousModules {
		if importPathHasPrefix(importPath, p) {
			return "", goUnknown
		}
	}
	for _, mod := range ix.goModules { // the longest path first
		if importPathHasPrefix(importPath, mod.Path) {
			return path.Clean(path.Join(mod.Dir, strings.TrimPrefix(importPath, mod.Path))), goInRepo
		}
	}
	return "", goOutside
}
