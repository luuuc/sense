package resolve

import (
	"path"
	"strings"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// rust.go binds Rust calls made through a struct-field chain. The extractor
// types the chain's root (`State(app): State<AppState>`, or `self` in an impl)
// but not its fields, because the struct usually lives in another file:
//
//	app.orders.insert(&req)   // FieldChain "AppState.orders"
//
// Scan builds the struct-field table from composes edges (each carries the
// field that holds its target), and the chain is walked here to the last
// field's type: the call binds OrderRepo::insert. A chain the table cannot
// walk keeps the surface text and resolves exactly as it did before.

// WithFieldTypes attaches the struct-field table (struct name → field name →
// the type the field holds) FieldChain requests walk, and returns the Index for
// chaining. Nil or omitted leaves every chain on its surface text.
func (ix *Index) WithFieldTypes(fields map[string]map[string]string) *Index {
	ix.fieldTypes = fields
	return ix
}

// rustChainTarget returns `Type::method` for a request whose FieldChain walks
// the field table to Type, and "" when any hop is unknown.
func (ix *Index) rustChainTarget(req Request) string {
	hops := strings.Split(req.FieldChain, ".")
	typ := hops[0]
	for _, field := range hops[1:] {
		typ = ix.fieldTypes[typ][field]
		if typ == "" {
			return ""
		}
	}
	method := req.Target[strings.LastIndexAny(req.Target, ".:")+1:]
	return typ + "::" + method
}

// ---- use-path lane ----
//
// A Rust call whose head came in through `use` (or is written out from
// crate/self/super) carries the item's full path in TargetImportPath:
// "crate::service::RoomService::create". The lane walks that path through the
// crate's module tree - src/lib.rs or src/main.rs at the root, then a.rs or
// a/mod.rs per module, inline `mod` blocks as qualified names inside a file -
// and binds the name in the file that defines it. A path into a crate some
// Cargo.toml declares as an outside dependency (tokio::), or std::, is external
// and dropped, never matched to a same-named repo function. Any other miss (a `pub use`
// re-export, an impl in another file) declines, and the edge resolves through
// the name-keyed lanes as before.

// RustCrate is one Cargo package in the repo: its name as code writes it
// (dashes become underscores) and its repo-relative folder.
type RustCrate struct {
	Name string
	Dir  string
}

// pathRoots are the first segments that make a path relative to the source.
var pathRoots = map[string]bool{"crate": true, "self": true, "super": true}

// rustStd are the crates every toolchain ships; a path into them is external
// even in a repo with no Cargo.toml the scan could read.
var rustStd = map[string]bool{"std": true, "core": true, "alloc": true}

// WithRustCrates attaches the workspace's crate table and the dependency
// names some Cargo.toml declares from outside the repo (no `path`), and
// returns the Index for chaining. Without crates the lane claims nothing. A
// path is dropped as external only with proof: its head is std/core/alloc or
// one of those dependencies.
func (ix *Index) WithRustCrates(crates []RustCrate, dependencies map[string]bool) *Index {
	ix.rustCrates = crates
	ix.rustDeps = dependencies
	return ix
}

// resolveRustImportPath binds a path-annotated Rust request. handled reports a
// terminal answer: a bind, or an external drop.
func (ix *Index) resolveRustImportPath(req Request) (Result, bool, bool) {
	if len(ix.rustCrates) == 0 {
		return Result{}, false, false
	}
	segs := strings.Split(req.TargetImportPath, "::")
	if rustStd[segs[0]] {
		return Result{External: true}, false, true
	}
	if len(segs) == 2 && segs[0] == "self" {
		// A bare name: the source file's own item, wherever the file sits.
		// Not defined there, it is macro-made or a prelude name, never
		// another file's function: drop it rather than guess.
		r, ok, _ := ix.bindRustName(req.SourceFileID, segs[1], req)
		return r, ok, true
	}
	if ix.definedInSource(req) {
		return Result{}, false, false
	}
	src := ix.rustFilePath[req.SourceFileID]
	crate, module, inSrc := ix.rustSourceModule(src)
	if pathRoots[segs[0]] && !inSrc {
		return Result{}, false, false // crate/self/super from its own root (tests/...)
	}
	start, rest, known := ix.rustPathStart(segs, crate, module)
	if !known {
		switch {
		case !ix.rustLocalHead(segs[0], src, crate, module, inSrc):
			if ix.rustDeps[segs[0]] {
				return Result{External: true}, false, true
			}
			return Result{}, false, false // no proof it is outside the repo
		case !inSrc:
			return Result{}, false, false // a tests/ or build.rs module tree of its own
		}
		start, rest = rustModule{crate, module}, segs // relative to the source module
	}
	return ix.bindRustPath(start, rest, req)
}

// definedInSource reports whether the source file defines the call's head
// itself. Rust keeps macros apart from types and functions, so a file can
// `use thiserror::Error` (a derive) and define `enum Error`: the local one is
// what the call names, and the name-keyed lanes bind it.
func (ix *Index) definedInSource(req Request) bool {
	head, _, _ := strings.Cut(req.Target, "::")
	for _, r := range ix.byQualified[head] {
		if r.FileID == req.SourceFileID && r.Kind != model.KindModule {
			return true
		}
	}
	return false
}

// rustModule is a module of one crate: the crate and its path from the root.
type rustModule struct {
	crate RustCrate
	path  []string
}

// rustPathStart reads the path's first segment: crate, self, super (any
// number), or a workspace crate's name. known is false for anything else.
func (ix *Index) rustPathStart(segs []string, crate RustCrate, module []string) (rustModule, []string, bool) {
	switch segs[0] {
	case "crate":
		return rustModule{crate, nil}, segs[1:], true
	case "self", "super":
		m := module
		for len(segs) > 0 && segs[0] == "super" && len(m) > 0 {
			m, segs = m[:len(m)-1], segs[1:]
		}
		if len(segs) > 0 && segs[0] == "self" {
			segs = segs[1:]
		}
		return rustModule{crate, m}, segs, true
	}
	for _, c := range ix.rustCrates {
		if c.Name == segs[0] {
			return rustModule{c, nil}, segs[1:], true
		}
	}
	return rustModule{}, nil, false
}

// rustLocalHead reports whether an unknown first segment is still a name
// local to the source: a module the source file declares, or a child module
// file. Such a path is relative to the source module (2018 edition).
func (ix *Index) rustLocalHead(head, src string, crate RustCrate, module []string, inSrc bool) bool {
	for _, r := range ix.byQualified[head] {
		if r.Path == src && r.Kind == model.KindModule {
			return true // `mod head;` or an inline `mod head {}`
		}
	}
	if !inSrc {
		return false
	}
	_, ok := ix.rustModuleFile(rustModule{crate, append(append([]string{}, module...), head)})
	return ok
}

// bindRustPath walks the longest module prefix of rest that is a file, then
// binds the remainder as a qualified name in that file.
func (ix *Index) bindRustPath(start rustModule, rest []string, req Request) (Result, bool, bool) {
	for k := len(rest) - 1; k >= 0; k-- {
		mod := rustModule{start.crate, append(append([]string{}, start.path...), rest[:k]...)}
		fileID, ok := ix.rustModuleFile(mod)
		if !ok {
			continue
		}
		name := strings.Join(rest[k:], "::")
		if r, ok, handled := ix.bindRustName(fileID, name, req); handled {
			return r, ok, handled
		}
		return ix.bindChildReexport(mod, name)
	}
	return Result{}, false, false
}

// bindRustName binds a qualified name defined in one file, or declines.
func (ix *Index) bindRustName(fileID int64, name string, req Request) (Result, bool, bool) {
	var defs []model.SymbolRef
	for _, r := range ix.byQualified[name] {
		if r.FileID == fileID {
			defs = append(defs, r)
		}
	}
	if len(defs) == 0 {
		return Result{}, false, false
	}
	return pickBest(defs, req.SourceFileID, extract.ConfidenceStatic), true, true
}

// bindChildReexport binds a name a module file does not define to the one
// definition among the module's direct child modules: `room::watch` where
// room/mod.rs has `pub use playback::*` and room/playback.rs defines watch.
// The path compiles, so the name is re-exported from somewhere; one candidate
// in the children is that somewhere, by convention rather than proof. None,
// or more than one, declines.
func (ix *Index) bindChildReexport(mod rustModule, name string) (Result, bool, bool) {
	dir := path.Join(append([]string{mod.crate.Dir, "src"}, mod.path...)...) + "/"
	var found []model.SymbolRef
	for _, r := range ix.byQualified[name] {
		rel, ok := strings.CutPrefix(r.Path, dir)
		if ok && (!strings.Contains(rel, "/") || strings.HasSuffix(rel, "/mod.rs") && strings.Count(rel, "/") == 1) {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		return Result{}, false, false
	}
	return Result{SymbolID: found[0].ID, Confidence: extract.ConfidenceConvention}, true, true
}

// rustModuleFile returns the file that holds a module: the crate root for the
// empty path, else a.rs or a/mod.rs.
func (ix *Index) rustModuleFile(m rustModule) (int64, bool) {
	src := path.Join(m.crate.Dir, "src")
	var candidates []string
	if len(m.path) == 0 {
		candidates = []string{path.Join(src, "lib.rs"), path.Join(src, "main.rs")}
	} else {
		dir := path.Join(append([]string{src}, m.path...)...)
		candidates = []string{dir + ".rs", path.Join(dir, "mod.rs")}
	}
	for _, c := range candidates {
		if id, ok := ix.rustFiles[c]; ok {
			return id, true
		}
	}
	return 0, false
}

// rustSourceModule returns the crate a source file belongs to (the deepest
// crate folder holding it) and its module path. inSrc is false for a file
// outside the crate's src/ (tests/, benches/, examples/): each is its own
// crate root, so only crate-name paths resolve from it.
func (ix *Index) rustSourceModule(file string) (RustCrate, []string, bool) {
	var crate RustCrate
	found := false
	dir := path.Dir(file)
	for _, c := range ix.rustCrates {
		if inScope(c.Dir, dir) && (!found || len(c.Dir) > len(crate.Dir)) {
			crate, found = c, true
		}
	}
	rel, inSrc := strings.CutPrefix(file, path.Join(crate.Dir, "src")+"/")
	if !found || !inSrc {
		return crate, nil, false
	}
	parts := strings.Split(strings.TrimSuffix(rel, ".rs"), "/")
	switch {
	case len(parts) == 1 && (parts[0] == "lib" || parts[0] == "main"):
		parts = nil
	case parts[len(parts)-1] == "mod":
		parts = parts[:len(parts)-1]
	}
	return crate, parts, true
}

// rustInheritsMismatch reports an inherits edge that cannot be real on the
// Rust side. Rust implements traits only, so a Rust source bound to anything
// else is a name collision: `impl std::error::Error for X` reaches the
// resolver as "Error" and must not land on the repo's own `enum Error`. And
// nothing outside Rust can extend a Rust type: a TypeScript `extends Error`
// (the JS builtin) must not land on a Rust `struct Error` either.
func (ix *Index) rustInheritsMismatch(req Request, r Result) bool {
	if req.Kind != model.EdgeInherits {
		return false
	}
	isTrait, targetIsRust := ix.rustSymbols[r.SymbolID]
	if ix.IsRustFile(req.SourceFileID) {
		return !isTrait
	}
	return targetIsRust
}
