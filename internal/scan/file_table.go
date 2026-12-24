package scan

import (
	"encoding/json"
	"fmt"
	"slices"
)

// A file table keeps, per file path, facts the resolver needs of every file. A
// scan only re-extracts changed files, so the table is persisted in sense_meta
// and each scan replaces the rows of the files it read and drops those of
// files that are gone. Failures degrade to a smaller table and a warning.

// syncFileTable folds rows, what this run read of the files at those paths,
// into the table stored under key, writes it back and returns it. files maps
// the path of every indexed file the table covers to its id.
func syncFileTable[T any](h *harness, key string, files map[string]int64, rows map[string][]T) map[string][]T {
	stored, raw := readFileTable[T](h, key)
	// The rows of a file linked again still hold, as its text did not change.
	edited := slices.DeleteFunc(slices.Clone(h.changedFileIDs), func(id int64) bool { return h.relinkedIDs[id] })
	changed, err := h.idx.FilePathsByIDs(h.ctx, edited)
	if err != nil {
		h.warnf("load changed files for %s: %v", key, err)
	}
	for _, p := range changed {
		delete(stored, p)
	}
	for p, r := range rows {
		stored[p] = r
	}
	for p := range stored {
		if _, ok := files[p]; !ok {
			delete(stored, p)
		}
	}
	writeFileTable(h, key, stored, raw)
	return stored
}

// readFileTable returns the persisted table and the raw value it was read
// from, which writeFileTable compares against.
func readFileTable[T any](h *harness, key string) (map[string][]T, string) {
	stored := map[string][]T{}
	raw, err := h.idx.ReadMeta(h.ctx, key)
	if err != nil || raw == "" {
		return stored, ""
	}
	if json.Unmarshal([]byte(raw), &stored) != nil {
		return map[string][]T{}, raw // corrupt: rebuilt from what changed
	}
	return stored, raw
}

// writeFileTable persists the table, skipping the write when it equals what
// was read (json.Marshal sorts map keys, so equal tables encode equally).
func writeFileTable[T any](h *harness, key string, stored map[string][]T, raw string) {
	if len(stored) == 0 {
		if raw == "" {
			return
		}
		if err := h.idx.DeleteMeta(h.ctx, key); err != nil {
			h.warnf("clear %s: %v", key, err)
		}
		return
	}
	data, _ := json.Marshal(stored) // strings only: cannot fail
	if string(data) == raw {
		return
	}
	if err := h.idx.WriteMeta(h.ctx, key, string(data)); err != nil {
		h.warnf("write %s: %v", key, err)
	}
}

// filePaths maps the path of every indexed file of the languages to its id, or
// returns nil when they cannot be read.
func (h *harness) filePaths(languages ...string) map[string]int64 {
	var ids []int64
	for _, lang := range languages {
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
		h.warnf("load file paths: %v", err)
		return nil
	}
	files := make(map[string]int64, len(paths))
	for id, p := range paths {
		files[p] = id
	}
	return files
}

func (h *harness) warnf(format string, args ...any) {
	_, _ = fmt.Fprintf(h.warn, "warn: "+format+"\n", args...)
}
