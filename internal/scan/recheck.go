package scan

import (
	"iter"
	"maps"
	"slices"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

// recheck.go compares the links of untouched files with the index. A common name
// can be used in thousands of files of which few link to anything new, and
// writing a file again costs far more than resolving its references.

// check takes files into the update for their links to be compared, and returns
// their ids, to mark as unlinked until it ends.
func (h *harness) check(files []*storedFile) []int64 {
	ids := make([]int64, len(files))
	for i, f := range files {
		ids[i] = f.id
		h.touched[f.fr.Rel] = true
		h.touchedLanguages[f.fr.Language] = true
		h.fileHashes[f.id] = f.fr.Hash
		h.relinkedIDs[f.id] = true
		var parents []pendingParent
		f.refs, parents = pendingLinks(f.id, f.fr, f.symbolIDs)
		h.pendingParents = append(h.pendingParents, parents...)
		if canCompare(f) {
			h.checked = append(h.checked, f)
		} else {
			h.rewrite(f)
		}
	}
	return ids
}

// canCompare reports whether the links of f can be told from its references
// alone. Swift and Dart pick among several links to one symbol, and extensions find
// their type late; a Go embedding decides on the links of the whole update; and
// a link without a line looks like one a later pass wrote.
func canCompare(f *storedFile) bool {
	return f.fr.Language != "swift" && f.fr.Language != "dart" && !slices.ContainsFunc(f.refs, func(pe pendingEdge) bool {
		return pe.Line == nil || f.fr.Language == "go" && pe.Kind == model.EdgeIncludes
	})
}

// rewrite has the links of f written again, like those of a changed file.
func (h *harness) rewrite(f *storedFile) {
	h.pendingEdges = append(h.pendingEdges, f.refs...)
	h.changedFileIDs = append(h.changedFileIDs, f.id)
	h.indexedFiles = append(h.indexedFiles, indexedFile{ID: f.id, Path: f.fr.Rel, Language: f.fr.Language})
	h.unwritten = slices.DeleteFunc(h.unwritten, func(u indexedFile) bool { return u.ID == f.id })
}

// refsAtHand yields every reference this update read, of changed files and of
// those it only checks.
func (h *harness) refsAtHand() iter.Seq[*pendingEdge] {
	return func(yield func(*pendingEdge) bool) {
		for pe := range pointers(h.pendingEdges) {
			if !yield(pe) {
				return
			}
		}
		for _, f := range h.checked {
			for pe := range pointers(f.refs) {
				if !yield(pe) {
					return
				}
			}
		}
	}
}

func pointers[T any](list []T) iter.Seq[*T] {
	return func(yield func(*T) bool) {
		for i := range list {
			if !yield(&list[i]) {
				return
			}
		}
	}
}

// filesAtHand is the files refsAtHand covers: what the index holds of their
// links may be out of date.
func (h *harness) filesAtHand() map[int64]bool {
	out := make(map[int64]bool, len(h.changedFileIDs)+len(h.checked))
	for _, id := range h.changedFileIDs {
		out[id] = true
	}
	for _, f := range h.checked {
		out[f.id] = true
	}
	return out
}

// linkRow is a link as the index stores it. Those of one source, target and kind
// share a row.
type linkRow struct {
	edgeKey
	line       int
	confidence float64
}

// takeDiffering moves the checked files whose links are not those of the index to
// the ones being written. It runs in the transaction that writes the links, once
// the resolver is complete.
func (h *harness) takeDiffering(st *edgeResolveState) error {
	if len(h.checked) == 0 {
		return nil
	}
	ids := make([]int64, len(h.checked))
	for i, f := range h.checked {
		ids[i] = f.id
	}
	indexed, err := h.idx.LinksFrom(h.ctx, ids)
	if err != nil {
		return err
	}
	types, err := h.idx.CallTypes(h.ctx, ids)
	if err != nil {
		return err
	}
	var differing, same []*storedFile
	ids = ids[:0]
	for _, f := range h.checked {
		links, calls := st.linksOf(f)
		if sameLinks(links, indexed[f.id]) && sameTypes(calls.known(), types[f.id]) {
			same = append(same, f)
		} else {
			differing = append(differing, f)
			ids = append(ids, f.id)
		}
	}
	h.checked = same
	if err := h.idx.DeleteParsedEdges(h.ctx, ids); err != nil {
		return err
	}
	for _, f := range differing {
		h.rewrite(f)
		for _, pe := range f.refs {
			if pe.Kind != model.EdgeIncludes {
				continue // written with those of the other files
			}
			if _, err := h.resolveOnePending(st, pe); err != nil {
				return err
			}
		}
	}
	return nil
}

// sameTypes reports whether the index holds the wanted types and no other.
func sameTypes(want []sqlite.CallType, have map[sqlite.CallType]bool) bool {
	return len(want) == len(have) && !slices.ContainsFunc(want, func(c sqlite.CallType) bool { return !have[c] })
}

// linksOf returns the rows that writing the links of f would leave, with how many
// there are of each, and the types of its calls.
func (st *edgeResolveState) linksOf(f *storedFile) (map[linkRow]int, callTypes) {
	var calls callTypes
	rows := map[linkRow]int{}
	last := map[edgeKey]linkRow{}
	add := func(pe *pendingEdge, target int64, confidence float64) {
		row := linkRow{edgeKey{pe.SourceID, target, pe.Kind, pe.FileID}, *pe.Line, confidence}
		if pe.SourceID == 0 {
			rows[row]++ // the text around it is no symbol, so each has its own row
		} else {
			last[row.edgeKey] = row
		}
	}
	for pe := range pointers(f.refs) {
		req := pe.request()
		if refs, ok := st.resolver.DispatchTargets(req); ok {
			for _, ref := range refs {
				add(pe, ref.ID, pe.Confidence)
			}
		} else if r, ok := st.resolver.Resolve(req); ok {
			add(pe, r.SymbolID, r.Confidence)
			calls.add(st.resolver, pe, r)
		}
	}
	for row := range maps.Values(last) {
		rows[row] = 1
	}
	return rows, calls
}

// sameLinks reports whether the index holds the wanted rows and no other. A row
// without a line is not the file's: a later pass wrote it, in place of the
// file's own if both link the same symbols, and does so again on every update.
func sameLinks(want map[linkRow]int, indexed []model.Edge) bool {
	have := make(map[linkRow]int, len(want))
	derived := map[edgeKey]bool{}
	for _, e := range indexed {
		key := edgeKey{targetID: e.TargetID, kind: e.Kind, fileID: e.FileID}
		if e.SourceID != nil {
			key.sourceID = *e.SourceID
		}
		if e.Line == nil {
			derived[key] = true
		} else {
			have[linkRow{key, *e.Line, e.Confidence}]++
		}
	}
	maps.DeleteFunc(want, func(row linkRow, _ int) bool { return derived[row.edgeKey] })
	return maps.Equal(want, have)
}
