package scan

// tsbarrels.go keeps the two TS/JS tables the resolver's import-path lane needs
// beyond the symbol refs (resolve/typescript.go):
//
//   - the file table, from sense_files, so a barrel holding only `export *`
//     lines (no symbols of its own) is still a file the lane can land on;
//   - the barrel table, persisted per path in sense_meta, because a scan only
//     re-extracts changed files: an unchanged barrel emits no re-export edges,
//     yet its forwards must still apply to the files that did change.
//
// An emptied barrel leaves nothing behind (see file_table.go). A smaller table
// only sends more imports back to the name-keyed lanes.

import (
	"path"
	"slices"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
	"github.com/luuuc/sense/internal/sqlite"
)

const tsReexportsMetaKey = "ts_reexports"

var tsLanguages = []string{"typescript", "tsx", "javascript", "svelte", "vue"}

// storedReexport is one barrel forward as persisted; the file is the map key.
type storedReexport struct {
	Name     string `json:"n"`
	Original string `json:"o,omitempty"`
	Module   string `json:"m"`
}

// tsTables is what syncTSTables hands to buildResolver.
type tsTables struct {
	files     map[string]int64
	reexports []resolve.TSReexport
}

// syncTSTables loads the TS/JS file table, folds this run's re-export edges
// into the persisted barrel table, writes it back, and returns both. A repo
// with no TS/JS files returns nil and touches nothing.
func (h *harness) syncTSTables() *tsTables {
	files := h.filePaths(tsLanguages...)
	if len(files) == 0 {
		return nil
	}
	pathByID := make(map[int64]string, len(files))
	for p, id := range files {
		pathByID[id] = p
	}
	rows := map[string][]storedReexport{}
	for _, pe := range h.pendingEdges {
		if p, ok := pathByID[pe.FileID]; ok && isReexport(pe.Kind, pe.TargetImportPath) {
			rows[p] = append(rows[p], reexportOf(pe.TargetName, pe.TargetInPackage, pe.TargetImportPath))
		}
	}
	stored := syncFileTable(h, tsReexportsMetaKey, files, rows)
	return &tsTables{files: files, reexports: reexportTable(stored, files)}
}

func isReexport(kind model.EdgeKind, module string) bool {
	return kind == model.EdgeImports && module != ""
}

// reexportOf reads one re-export edge: `export * from m` arrives as the name
// "*", `export { a as b } from m` as target b with a inside m.
func reexportOf(target, inModule, module string) storedReexport {
	if inModule == "*" {
		return storedReexport{Name: "*", Module: module}
	}
	return storedReexport{Name: target, Original: inModule, Module: module}
}

// addForwarded adds the names that barrels of the update start or stop
// forwarding. A barrel declares none of them, so its symbols do not tell.
func (h *harness) addForwarded(c *changedSet, changed []*fileResult, gone []string, known map[string]sqlite.CachedFile) error {
	stored, _ := readFileTable[storedReexport](h, tsReexportsMetaKey)
	now := map[string][]storedReexport{}
	for _, rel := range gone {
		now[rel] = nil
	}
	for _, fr := range changed {
		if !slices.Contains(tsLanguages, fr.Language) {
			continue
		}
		now[fr.Rel] = nil
		for _, e := range fr.Edges {
			if isReexport(e.Kind, e.TargetImportPath) {
				now[fr.Rel] = append(now[fr.Rel], reexportOf(e.TargetQualified, e.TargetInPackage, e.TargetImportPath))
			}
		}
	}
	f := forwards{h: h, table: stored, known: known, names: c.names, seen: map[int64]bool{}}
	for rel, rows := range now {
		for _, r := range slices.Concat(rows, stored[rel]) {
			if slices.Contains(rows, r) != slices.Contains(stored[rel], r) {
				f.add(rel, r)
			}
		}
	}
	declared, err := h.idx.DeclaredSymbols(h.ctx, f.files)
	for _, symbols := range declared {
		for _, s := range symbols {
			c.names.add(s.Qualified)
		}
	}
	return err
}

// forwards collects what barrel lines forward: names, and the files all of
// whose symbols they pass on.
type forwards struct {
	h     *harness
	table map[string][]storedReexport
	known map[string]sqlite.CachedFile
	names nameSet
	files []int64
	seen  map[int64]bool
	// modules finds files by module, and paths names them, once a line needs it.
	modules *resolve.Index
	paths   map[int64]string
}

// add follows one line of the barrel at rel, through the barrels it forwards.
func (f *forwards) add(rel string, r storedReexport) {
	if r.Name != "*" {
		f.names.add(r.Name)
		return
	}
	f.loadModules()
	id, ok := f.modules.TSModuleFile(r.Module, path.Dir(rel))
	if !ok || f.seen[id] {
		return
	}
	f.seen[id] = true
	f.files = append(f.files, id)
	for _, next := range f.table[f.paths[id]] {
		f.add(f.paths[id], next)
	}
}

func (f *forwards) loadModules() {
	if f.modules != nil {
		return
	}
	ids := map[string]int64{}
	f.paths = map[int64]string{}
	for p, file := range f.known {
		if ex := extensionOf(p); ex != nil && slices.Contains(tsLanguages, ex.Language()) {
			ids[p], f.paths[file.ID] = file.ID, p
		}
	}
	f.modules = resolve.NewIndex(nil).WithTSFiles(ids).WithTSModules(f.h.collectTSModules())
}

func reexportTable(stored map[string][]storedReexport, files map[string]int64) []resolve.TSReexport {
	var out []resolve.TSReexport
	for p, rs := range stored {
		for _, r := range rs {
			out = append(out, resolve.TSReexport{FileID: files[p], Name: r.Name, Original: r.Original, Module: r.Module})
		}
	}
	return out
}
