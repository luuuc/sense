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
		if p, ok := pathByID[pe.FileID]; ok && pe.Kind == model.EdgeImports && pe.TargetImportPath != "" {
			rows[p] = append(rows[p], reexportOf(pe))
		}
	}
	stored := syncFileTable(h, tsReexportsMetaKey, files, rows)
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
