package scan

// gomodules.go collects the repo's go.mod module table for the resolver's Go
// path lane. Collection runs from DISK at resolve time (not from the changed
// file set), so the incremental pipeline sees the same table as a full scan;
// the walk mirrors collectPaths' skip rules (dot-dirs, the ignore matcher) so
// fixture and testdata go.mod files never enter the table (a fixture module
// would make third-party imports dir-bind into fixture code).

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/resolve"
)

// collectGoModules walks the root for go.mod files and parses their module
// paths. Errors shrink the table instead of failing the scan: a missing
// module means the path lane stays inert for its imports (today's behavior),
// which is the sound degradation direction.
//
// The table is read once per update: finding what to relink needs it before the
// resolver does.
func (h *harness) collectGoModules() []resolve.GoModule {
	if h.goModules != nil {
		return h.goModules
	}
	var mods []resolve.GoModule
	for _, rel := range h.walkConfigFiles(func(name string) bool { return name == "go.mod" }) {
		data, err := os.ReadFile(filepath.Join(h.root, rel))
		if err != nil {
			continue
		}
		if mp := goModModulePath(data); mp != "" {
			mods = append(mods, resolve.GoModule{Path: mp, Dir: filepath.ToSlash(filepath.Dir(rel))})
		}
	}
	h.goModules = mods
	return mods
}

// importsOutside reports whether an edge's target comes from an import that
// none of the repo's modules holds: the standard library or a dependency. The
// resolver never binds it.
func (h *harness) importsOutside(language string, e extract.EmittedEdge) bool {
	if language != "go" || e.TargetImportPath == "" {
		return false
	}
	mods := h.collectGoModules()
	return len(mods) > 0 && !slices.ContainsFunc(mods, func(m resolve.GoModule) bool {
		return e.TargetImportPath == m.Path || strings.HasPrefix(e.TargetImportPath, m.Path+"/")
	})
}

// walkConfigFiles returns the repo-relative paths of the files whose name keep
// accepts, skipping symlinks, dot-dirs and whatever the ignore matcher
// excludes. File reads happen after the walk so no filesystem operation runs
// inside the callback.
func (h *harness) walkConfigFiles(keep func(name string) bool) []string {
	var rels []string
	_ = filepath.WalkDir(h.root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if cerr := h.ctx.Err(); cerr != nil {
			return cerr
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		rel, relErr := filepath.Rel(h.root, p)
		if relErr != nil {
			rel = p
		}
		if d.IsDir() {
			if p == h.root {
				return nil
			}
			if strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			if h.matcher.Match(rel, true) {
				return fs.SkipDir
			}
			return nil
		}
		if keep(d.Name()) && !h.matcher.Match(rel, false) {
			rels = append(rels, rel)
		}
		return nil
	})
	return rels
}

// goModModulePath extracts the module path from go.mod content: the first
// `module <path>` directive, comments and optional quotes stripped.
func goModModulePath(data []byte) string {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(line, "module")
		if !ok {
			continue
		}
		if rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
			continue
		}
		if i := strings.Index(rest, "//"); i >= 0 {
			rest = rest[:i]
		}
		rest = strings.Trim(strings.TrimSpace(rest), `"`)
		if rest != "" {
			return rest
		}
	}
	return ""
}
