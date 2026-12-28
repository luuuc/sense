package resolve

// typescript.go holds the TypeScript/JavaScript resolution rules.
//
// A `Type.method` target from a TS/JS source carries a receiver type the
// extractor read off the source (a field, constructor parameter property,
// annotation or `new Type()`; see extract/tsjs/receivers.go). By the time the
// leaf fallback runs, exact lookup and the inherited-method walk have both
// missed, so the method is not on that type or any indexed ancestor: an
// interface whose members are not symbols, or a base class outside the repo.
// The generic "receiver type is indexed, so an inherited or reopened method is
// plausible" allowance exists for Ruby's open classes; JS classes do not reopen,
// so here the leaf binding is a guess on another class's same-named method and
// must sit below the graph floor (decision 0003).

import (
	"path"
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// isTSJSLanguage reports whether a source language comes from the tsjs
// extractors.
func isTSJSLanguage(lang string) bool {
	switch lang {
	case "typescript", "tsx", "javascript", "svelte", "vue":
		return true
	}
	return false
}

// TSModules is the repo's module table for bare import specifiers, collected
// by scan from tsconfig*.json and package.json files. Paths are repo-relative
// and slash-separated.
type TSModules struct {
	// Aliases are tsconfig `paths` entries, plus each `baseUrl` as the alias
	// `*` -> `<baseUrl>/*`.
	Aliases []TSAlias
	// Packages maps a workspace package name to its folder.
	Packages map[string]string
	// Dependencies are the npm package names some package.json declares, other
	// than workspace/file/link ones: proof a specifier is outside the repo.
	Dependencies map[string]bool
}

// TSAlias is one tsconfig `paths` entry. It applies to files under Scope, the
// tsconfig's folder; a pattern and its targets may each hold one `*`.
type TSAlias struct {
	Scope   string
	Pattern string
	Targets []string
}

// TSReexport is one barrel forward, read by scan off the tsjs extractor's
// re-export imports edges: FileID re-exports Name (or every name, for "*")
// from Module, where it is called Original ("default" for a default export,
// which is assumed to carry the exported name).
type TSReexport struct {
	FileID   int64
	Name     string
	Original string
	Module   string
}

// maxBarrelDepth bounds how many barrels the lane walks through for one name.
const maxBarrelDepth = 8

// WithTSFiles adds files to the lane's path table, which NewIndex builds from
// symbols alone, so a file with none (a barrel of `export *` lines) is still a
// module the lane can land on. Returns the Index for chaining.
func (ix *Index) WithTSFiles(files map[string]int64) *Index {
	for p, id := range files {
		ix.tsFiles[p] = id
	}
	return ix
}

// WithTSReexports attaches the barrel table the lane follows when a name is not
// defined in the imported file, and returns the Index for chaining.
func (ix *Index) WithTSReexports(reexports []TSReexport) *Index {
	ix.tsReexports = make(map[int64][]TSReexport, len(reexports))
	for _, r := range reexports {
		ix.tsReexports[r.FileID] = append(ix.tsReexports[r.FileID], r)
	}
	return ix
}

// WithTSModules attaches the module table the import-path lane maps bare
// specifiers through, and returns the Index for chaining. Without it a bare
// specifier always falls back to the name-keyed lanes.
func (ix *Index) WithTSModules(m TSModules) *Index {
	ix.tsModules = m
	return ix
}

// tsModuleSuffixes are the files a TS/JS module path can name, in the order
// the TypeScript resolver tries them: the path itself, the path with an
// extension, then the folder's index file.
var tsModuleSuffixes = []string{
	"", ".ts", ".tsx", ".d.ts", ".js", ".jsx", ".mjs", ".cjs",
	"/index.ts", "/index.tsx", "/index.js", "/index.jsx",
}

// resolveTSImportPath is the import-path lane: an edge the tsjs extractor
// annotated with the module its target was imported from binds to the symbol
// of that name inside that module's file. A module proven external (a declared
// npm dependency, a node builtin) drops the edge. The bool handled reports
// whether the lane claimed the request; any other miss (no file found, the
// name not defined there: a barrel re-export, which only leaves a constant
// stub, a default export under another name, an inherited method) returns false
// and the request takes the name-keyed lanes as before.
func (ix *Index) resolveTSImportPath(req Request) (Result, bool, bool) {
	if req.Kind == model.EdgeImports {
		// Re-export bookkeeping (see WithTSReexports): it named a module, never
		// a symbol, and is dropped as it always was.
		return Result{}, false, true
	}
	for _, stem := range ix.tsModuleStems(req.TargetImportPath, ix.fileDir[req.SourceFileID]) {
		if fileID, found := ix.tsModuleFile(stem); found {
			return ix.bindInTSFile(fileID, req)
		}
	}
	if ix.isExternalTSModule(req.TargetImportPath) {
		return Result{External: true}, false, true
	}
	return Result{}, false, false
}

// bindInTSFile binds the request's name inside one file, following the file's
// barrel re-exports when it does not define it there, or declines. For
// `Helper.make` the walk finds the file that defines `Helper`, then binds
// `Helper.make` in it.
func (ix *Index) bindInTSFile(fileID int64, req Request) (Result, bool, bool) {
	head, rest, dotted := strings.Cut(req.TargetInPackage, ".")
	defFile, name, found := ix.definingTSFile(fileID, head, false, map[tsName]bool{}, 0)
	if !found {
		return Result{}, false, false
	}
	if dotted {
		name += "." + rest
	}
	matches := ix.tsDefinitions(defFile, name)
	if len(matches) == 0 && dotted {
		matches = ix.tsInherited(defFile, name)
	}
	if len(matches) == 0 {
		return Result{}, false, false
	}
	// The import itself witnesses the receiver: `fmt.money()` through
	// `import * as fmt` was emitted unresolved (lowercase receiver), but a hit
	// in the imported file is as certain as a typed one.
	return pickBest(matches, req.SourceFileID, extract.ConfidenceStatic), true, true
}

// addTSClass notes a TS/JS class or interface.
func (ix *Index) addTSClass(r model.SymbolRef) {
	if isTypeRef(r) {
		ix.tsClasses[r.ID] = r
		ix.addAngularClass(r)
	}
}

// AddTSParent records a direct parent of a TS/JS class, by symbol id. Other
// languages' classes are left out.
func (ix *Index) AddTSParent(child, parent int64) {
	if ix.tsClasses[child].ID != 0 && ix.tsClasses[parent].ID != 0 {
		ix.tsParents[child] = append(ix.tsParents[child], parent)
	}
}

// tsInherited returns the method that a class of a file has from its nearest
// parent, for `Class.method`. It goes by the class and not by its name: an
// abstract I18nService and the I18nService that implements it have different
// parents.
func (ix *Index) tsInherited(fileID int64, qualified string) []model.SymbolRef {
	class, method, _ := strings.Cut(qualified, ".")
	seen := map[int64]bool{}
	level := ix.tsDefinitions(fileID, class)
	for len(level) > 0 {
		var found, above []model.SymbolRef
		for _, c := range level {
			if seen[c.ID] {
				continue
			}
			seen[c.ID] = true
			found = append(found, ix.tsDefinitions(c.FileID, c.Qualified+"."+method)...)
			for _, p := range ix.tsParents[c.ID] {
				above = append(above, ix.tsClasses[p])
			}
		}
		if len(found) > 0 {
			return found
		}
		level = above
	}
	return nil
}

// tsName is one (file, name) step of a barrel walk, for its cycle guard.
type tsName struct {
	file      int64
	name      string
	asDefault bool
}

// definingTSFile returns the file that defines name as seen from fileID, and
// the name it has there, walking re-exports depth-first. asDefault says that the
// name stands for the file's default export, whatever that is called.
func (ix *Index) definingTSFile(fileID int64, name string, asDefault bool, seen map[tsName]bool, depth int) (int64, string, bool) {
	step := tsName{fileID, name, asDefault}
	if depth > maxBarrelDepth || seen[step] {
		return 0, "", false
	}
	seen[step] = true
	if len(ix.tsDefinitions(fileID, name)) > 0 {
		return fileID, name, true
	}
	if name, ok := ix.inComponent(fileID, name); ok {
		return fileID, name, true
	}
	for _, r := range ix.tsReexports[fileID] {
		next, ok := forwardedName(r, name, asDefault)
		if !ok {
			continue
		}
		for _, stem := range ix.tsModuleStems(r.Module, ix.fileDir[fileID]) {
			if f, found := ix.tsModuleFile(stem); found {
				if r.Name == "*" && ix.components.names[f] != "" {
					break // `*` leaves out the default export, which the component is
				}
				if def, n, ok := ix.definingTSFile(f, next, isDefault(r), seen, depth+1); ok {
					return def, n, true
				}
				break
			}
		}
	}
	return 0, "", false
}

// forwardedName reports whether a re-export forwards name, and what the name
// is called in the module it forwards to. A default import may use any name, so
// one that is not known to be a default has to carry the name of what the file
// passes on.
func forwardedName(r TSReexport, name string, asDefault bool) (string, bool) {
	switch {
	case r.Name == "default" && isDefault(r):
		return name, asDefault
	case r.Name == "default":
		return r.Original, asDefault || name == r.Original
	case r.Name == "*":
		return name, true
	case r.Name != name:
		return "", false
	case isDefault(r):
		return name, true
	}
	return r.Original, true
}

func isDefault(r TSReexport) bool {
	return r.Original == "default" || r.Original == "" && r.Name != "*"
}

// tsDefinitions returns the symbols named qualified that a file defines. A
// constant the file re-exports (`export { X } from`) is a stub that names X
// without defining it, so it does not count.
func (ix *Index) tsDefinitions(fileID int64, qualified string) []model.SymbolRef {
	forwards := func(r TSReexport) bool { return r.Name == qualified }
	var out []model.SymbolRef
	for _, m := range slices.Concat(ix.byQualified[qualified], ix.components.byQualified[qualified]) {
		if m.FileID == fileID && (m.Kind != model.KindConstant || !slices.ContainsFunc(ix.tsReexports[fileID], forwards)) {
			out = append(out, m)
		}
	}
	return out
}

// TSModuleFile returns the indexed file a specifier names when written in a file
// of fromDir.
func (ix *Index) TSModuleFile(spec, fromDir string) (int64, bool) {
	for _, stem := range ix.tsModuleStems(spec, fromDir) {
		if id, ok := ix.tsModuleFile(stem); ok {
			return id, true
		}
	}
	return 0, false
}

// tsModuleStems lists the repo paths a specifier can name, in the order they
// are tried: a relative one (`./`-prefixed by the extractor) names exactly one;
// a bare one goes through the tsconfig aliases in scope of the importing
// file's folder, then workspace packages.
func (ix *Index) tsModuleStems(spec, fromDir string) []string {
	if rel, ok := strings.CutPrefix(spec, "./"); ok {
		return []string{rel}
	}
	return append(aliasStems(ix.tsModules.Aliases, spec, fromDir), workspaceStems(ix.tsModules.Packages, spec)...)
}

// aliasStems substitutes a specifier into the best alias in scope: the one
// with the longest literal prefix, as TypeScript picks among `paths`, and
// among equals the one declared nearest the importing file (two apps that
// each map `@/*` to their own src).
func aliasStems(aliases []TSAlias, spec, fromDir string) []string {
	best, bestLen, bestDepth, capture := -1, -1, -1, ""
	for i, a := range aliases {
		c, n, ok := matchAlias(a.Pattern, spec)
		depth := strings.Count(a.Scope, "/")
		if !ok || !inScope(a.Scope, fromDir) || n < bestLen || (n == bestLen && depth <= bestDepth) {
			continue
		}
		best, bestLen, bestDepth, capture = i, n, depth, c
	}
	if best < 0 {
		return nil
	}
	stems := make([]string, 0, len(aliases[best].Targets))
	for _, t := range aliases[best].Targets {
		stems = append(stems, strings.Replace(t, "*", capture, 1))
	}
	return stems
}

// matchAlias matches a specifier against a `paths` pattern, returning what the
// `*` captured and the length of the literal prefix that ranks the match.
func matchAlias(pattern, spec string) (string, int, bool) {
	prefix, suffix, wild := strings.Cut(pattern, "*")
	if !wild {
		return "", len(prefix), spec == pattern
	}
	if len(spec) < len(prefix)+len(suffix) || !strings.HasPrefix(spec, prefix) || !strings.HasSuffix(spec, suffix) {
		return "", 0, false
	}
	return spec[len(prefix) : len(spec)-len(suffix)], len(prefix), true
}

// inScope reports whether a file in dir is governed by a tsconfig in scope.
func inScope(scope, dir string) bool {
	return scope == "." || dir == scope || strings.HasPrefix(dir, scope+"/")
}

// workspaceStems maps `@scope/pkg` or `@scope/pkg/sub` to the paths a
// workspace package's entry or subpath usually lives at.
func workspaceStems(packages map[string]string, spec string) []string {
	name := tsPackageName(spec)
	dir, ok := packages[name]
	if !ok {
		return nil
	}
	if sub := strings.TrimPrefix(spec[len(name):], "/"); sub != "" {
		return []string{path.Join(dir, sub), path.Join(dir, "src", sub)}
	}
	return []string{path.Join(dir, "src/index"), path.Join(dir, "index"), path.Join(dir, "lib/index")}
}

// isExternalTSModule reports proof that a specifier leaves the repo: a node
// builtin, or a package some package.json declares as an npm dependency that
// is not also a workspace package.
func (ix *Index) isExternalTSModule(spec string) bool {
	if strings.HasPrefix(spec, "node:") {
		return true
	}
	name := tsPackageName(spec)
	_, workspace := ix.tsModules.Packages[name]
	return ix.tsModules.Dependencies[name] && !workspace
}

// tsPackageName is the npm package a bare specifier names: `@scope/pkg` for a
// scoped one, the first segment otherwise.
func tsPackageName(spec string) string {
	parts := strings.SplitN(spec, "/", 3)
	if strings.HasPrefix(spec, "@") && len(parts) > 1 {
		return parts[0] + "/" + parts[1]
	}
	return parts[0]
}

// tsModuleFile finds the indexed file a module path names. ESM-style TS
// imports write the emitted `.js` extension for a `.ts` source, so a `.js`
// path also tries its extensionless stem.
func (ix *Index) tsModuleFile(module string) (int64, bool) {
	stems := []string{module}
	if ext := path.Ext(module); ext == ".js" || ext == ".jsx" || ext == ".mjs" || ext == ".cjs" {
		stems = append(stems, strings.TrimSuffix(module, ext))
	}
	for _, stem := range stems {
		for _, suffix := range tsModuleSuffixes {
			if id, ok := ix.tsFiles[stem+suffix]; ok {
				return id, true
			}
		}
	}
	return 0, false
}
