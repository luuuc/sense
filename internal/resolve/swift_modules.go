package resolve

// swift_modules.go answers which declarations a Swift file can see. A file
// names a type only from its own module or one it imports, so a same-named
// type anywhere else is a coincidence. Modules come from the local packages'
// Package.swift; every file outside a package is the app, one module, since
// Xcode's target membership is not read.

import (
	"cmp"
	"path"
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/extract/swift"
	"github.com/luuuc/sense/internal/model"
)

// SwiftFile is one Swift source of the scan: its path and the modules it
// imports.
type SwiftFile struct {
	Path    string
	Imports map[string]bool
}

// SwiftPackage is one local package: its directory, and the target name for
// each directory its manifest gives a `path:`, relative to the package.
type SwiftPackage struct {
	Dir     string
	Targets map[string]string
}

const (
	swiftApp     = ""  // every file outside a package
	swiftUnknown = "?" // in a package, under no target we can name
)

// swiftSourceRoots hold one directory per target when the manifest names no
// path.
var swiftSourceRoots = map[string]bool{"Sources": true, "Source": true, "src": true, "srcs": true, "Tests": true, "Plugins": true}

// WithSwift records the scan's Swift files and the repo's local packages, and
// returns the Index for chaining. A file is listed even when it declares
// nothing: one that only extends a type with an init has no symbol to learn
// its language from.
func (ix *Index) WithSwift(files map[int64]SwiftFile, packages []SwiftPackage) *Index {
	ix.swiftFiles = files
	for id := range files {
		ix.fileLang[id] = "swift"
	}
	// The innermost package owns a file.
	ix.swiftPackages = slices.Clone(packages)
	slices.SortStableFunc(ix.swiftPackages, func(a, b SwiftPackage) int { return cmp.Compare(len(b.Dir), len(a.Dir)) })
	ix.swiftModules, ix.swiftDirModule = map[string]bool{}, map[string]string{}
	var dotted []model.SymbolRef
	for _, refs := range ix.byQualified {
		for _, r := range refs {
			if r.Language != "swift" {
				continue
			}
			ix.swiftModules[ix.swiftModule(r.Path)] = true
			if strings.Contains(r.Qualified, ".") {
				dotted = append(dotted, r)
			}
		}
	}
	// `extension Models.List` names its members Models.List.title: list them
	// under List.title too, the name every use is looked up by.
	slices.SortFunc(dotted, func(a, b model.SymbolRef) int {
		return cmp.Or(model.CompareWalk(a.Path, b.Path), cmp.Compare(len(a.Qualified), len(b.Qualified)),
			cmp.Compare(a.Qualified, b.Qualified))
	})
	for _, r := range dotted {
		if name, module := ix.swiftWithoutModule(r.Qualified); module != "" {
			ix.byQualified[name] = append(ix.byQualified[name], r)
		}
	}
	return ix
}

// swiftModule returns the module a file belongs to, one lookup per directory.
func (ix *Index) swiftModule(file string) string {
	dir := path.Dir(file)
	module, ok := ix.swiftDirModule[dir]
	if !ok {
		module = ix.findSwiftModule(file)
		ix.swiftDirModule[dir] = module
	}
	return module
}

func (ix *Index) findSwiftModule(file string) string {
	for _, p := range ix.swiftPackages {
		rel, ok := file, true
		if p.Dir != "." {
			rel, ok = strings.CutPrefix(file, p.Dir+"/")
		}
		if !ok {
			continue
		}
		for dir := path.Dir(rel); dir != "."; dir = path.Dir(dir) {
			if name := p.Targets[dir]; name != "" {
				return name
			}
		}
		if parts := strings.SplitN(rel, "/", 3); len(parts) == 3 && swiftSourceRoots[parts[0]] {
			return parts[1]
		}
		return swiftUnknown
	}
	return swiftApp
}

// swiftSees reports whether the source file can name candidate m. module is
// the one the code spelled out (`Models.List`), or "". A bare SwiftUI name in
// a file that imports SwiftUI is SwiftUI's even when an imported package has
// its own: only a type of the file's own module shadows a framework's.
func (ix *Index) swiftSees(m model.SymbolRef, src SwiftFile, module string) bool {
	theirs, ours := ix.swiftModule(m.Path), ix.swiftModule(src.Path)
	isType := isCSharpType(m.Kind)
	switch {
	case module != "" && isType:
		return theirs == module
	case theirs == ours:
		return true
	case isType && src.Imports["SwiftUI"] && swift.IsSwiftUIType(m.Qualified):
		return false
	}
	return theirs == swiftUnknown || ours == swiftUnknown || src.Imports[theirs]
}

// swiftCandidates narrows the declarations a name matched to those the source
// can see, nearest directory first, so an iOS file prefers the iOS target's
// type to the macOS one. A name the file has
// written must be visible. A member
// reached through a value's type does not: the type can come from a module
// the file never imports. A type can hold or adopt only a type, so a function
// called like one (`let title = Localized("a")`) is no candidate for that.
// Other languages' candidates come back unchanged.
func (ix *Index) swiftCandidates(matches []model.SymbolRef, req Request, written bool) []model.SymbolRef {
	src, ok := ix.swiftFiles[req.SourceFileID]
	if !ok {
		return matches
	}
	if req.Kind == model.EdgeComposes || req.Kind == model.EdgeInherits {
		matches = slices.DeleteFunc(slices.Clone(matches), func(m model.SymbolRef) bool {
			return m.Kind == model.KindFunction || m.Kind == model.KindMethod
		})
	}
	var visible []model.SymbolRef
	for _, m := range matches {
		if ix.swiftSees(m, src, req.swiftModule) {
			visible = append(visible, m)
		}
	}
	if len(visible) == 0 {
		for _, m := range matches {
			if !written || ix.swiftExtensionMember(m) {
				visible = append(visible, m)
			}
		}
	}
	dir := path.Dir(src.Path)
	slices.SortStableFunc(visible, func(a, b model.SymbolRef) int {
		return cmp.Compare(SharedSegments(dir, path.Dir(b.Path)), SharedSegments(dir, path.Dir(a.Path)))
	})
	return visible
}

// swiftExtensionMember reports whether m was added to a type its module does
// not declare. Such a member is usable without importing that module, as long
// as something in the build does.
func (ix *Index) swiftExtensionMember(m model.SymbolRef) bool {
	owner, _ := ix.swiftWithoutModule(trimLastSegment(m.Qualified, "."))
	if owner == "" {
		return false
	}
	for _, t := range ix.byQualified[owner] {
		if isCSharpType(t.Kind) && ix.swiftModule(t.Path) == ix.swiftModule(m.Path) {
			return false
		}
	}
	return true
}

// swiftWithoutModule splits a module the code spelled out off a name:
// `Models.List` is List in Models. A type of the same name as its module
// (`PixelKit.fire`) keeps it.
func (ix *Index) swiftWithoutModule(written string) (name, module string) {
	head, rest, dotted := strings.Cut(written, ".")
	first, _, _ := strings.Cut(rest, ".")
	if !dotted || !ix.swiftModules[head] || len(ix.byQualified[head+"."+first]) > 0 || len(ix.byQualified[first]) == 0 {
		return written, ""
	}
	return rest, head
}

// SharedSegments counts the leading directories two slash paths share.
func SharedSegments(a, b string) int {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	n := 0
	for n < len(as) && n < len(bs) && as[n] == bs[n] {
		n++
	}
	return n
}
