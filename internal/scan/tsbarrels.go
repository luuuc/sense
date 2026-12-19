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
// Each scan replaces the stored forwards of every TS/JS file it re-extracted
// (an emptied barrel leaves nothing behind) and drops those of files that no
// longer exist. Failures degrade to a smaller table, which only sends more
// imports back to the name-keyed lanes.

import (
	"encoding/json"
	"fmt"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

const tsReexportsMetaKey = "ts_reexports"

var tsLanguages = []string{"typescript", "tsx", "javascript"}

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
	files := h.tsFilePaths()
	if len(files) == 0 {
		return nil
	}
	stored, raw := h.readStoredReexports()
	changed, err := h.idx.FilePathsByIDs(h.ctx, h.changedFileIDs)
	if err != nil {
		h.warnf("load changed TS files: %v", err)
	}
	for _, p := range changed {
		delete(stored, p)
	}
	pathByID := make(map[int64]string, len(files))
	for p, id := range files {
		pathByID[id] = p
	}
	for _, pe := range h.pendingEdges {
		if p, ok := pathByID[pe.FileID]; ok && pe.Kind == model.EdgeImports && pe.TargetImportPath != "" {
			stored[p] = append(stored[p], reexportOf(pe))
		}
	}
	for p := range stored {
		if _, ok := files[p]; !ok {
			delete(stored, p)
		}
	}
	h.writeStoredReexports(stored, raw)
	return &tsTables{files: files, reexports: reexportTable(stored, files)}
}

// reexportOf reads one re-export edge: `export * from m` arrives as the name
// "*", `export { a as b } from m` as target b with a inside m.
func reexportOf(pe pendingEdge) storedReexport {
	if pe.TargetInPackage == "*" {
		return storedReexport{Name: "*", Module: pe.TargetImportPath}
	}
	return storedReexport{Name: pe.TargetName, Original: pe.TargetInPackage, Module: pe.TargetImportPath}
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

// tsFilePaths maps every indexed TS/JS file's path to its id.
func (h *harness) tsFilePaths() map[string]int64 {
	var ids []int64
	for _, lang := range tsLanguages {
		set, err := h.idx.FileIDsByLanguage(h.ctx, lang)
		if err != nil {
			h.warnf("load %s files: %v", lang, err)
			continue
		}
		for id := range set {
			ids = append(ids, id)
		}
	}
	paths, err := h.idx.FilePathsByIDs(h.ctx, ids)
	if err != nil {
		h.warnf("load TS file paths: %v", err)
		return nil
	}
	files := make(map[string]int64, len(paths))
	for id, p := range paths {
		files[p] = id
	}
	return files
}

// readStoredReexports returns the persisted barrel table and the raw value it
// was read from, which writeStoredReexports compares against.
func (h *harness) readStoredReexports() (map[string][]storedReexport, string) {
	stored := map[string][]storedReexport{}
	raw, err := h.idx.ReadMeta(h.ctx, tsReexportsMetaKey)
	if err != nil || raw == "" {
		return stored, ""
	}
	if json.Unmarshal([]byte(raw), &stored) != nil {
		return map[string][]storedReexport{}, raw // corrupt: rebuilt from what changed
	}
	return stored, raw
}

// writeStoredReexports persists the barrel table, skipping the write when it
// equals what was read (json.Marshal sorts map keys, so equal tables encode
// equally).
func (h *harness) writeStoredReexports(stored map[string][]storedReexport, raw string) {
	if len(stored) == 0 {
		if raw == "" {
			return
		}
		if err := h.idx.DeleteMeta(h.ctx, tsReexportsMetaKey); err != nil {
			h.warnf("clear %s: %v", tsReexportsMetaKey, err)
		}
		return
	}
	data, _ := json.Marshal(stored) // strings only: cannot fail
	if string(data) == raw {
		return
	}
	if err := h.idx.WriteMeta(h.ctx, tsReexportsMetaKey, string(data)); err != nil {
		h.warnf("write %s: %v", tsReexportsMetaKey, err)
	}
}

func (h *harness) warnf(format string, args ...any) {
	_, _ = fmt.Fprintf(h.warn, "warn: "+format+"\n", args...)
}
