package scan

import (
	"fmt"
	"maps"
	"slices"

	"github.com/luuuc/sense/internal/sqlite"
)

// relink_types.go catches what the text of an update cannot tell: a base, mixin
// or field that keeps its last word but is another type now, as when
// `< Shop::Order` becomes `< Store::Order`, or only a using line changes. The
// resolver alone knows, so the links are compared once it has written them.

// resolveLinks resolves the links of the update, and once more with the files
// that use a type whose bases turn out to be others.
func (h *harness) resolveLinks() error {
	edges, unresolved, external, ambiguous := h.edges, h.unresolved, h.droppedExternal, h.ambiguous
	if err := h.resolvePhase(); err != nil {
		return err
	}
	again, err := h.relinkRebound()
	if err != nil || !again {
		return err
	}
	h.edges, h.unresolved, h.droppedExternal, h.ambiguous = edges, unresolved, external, ambiguous
	return h.resolvePhase()
}

// relinkRebound writes the untouched files that use a rebound type, and reports
// whether there are any.
func (h *harness) relinkRebound() (bool, error) {
	c, err := h.reboundTypes()
	if err != nil || len(c.types) == 0 {
		return false, err
	}
	if err := h.addTypeNames(c); err != nil {
		return false, err
	}
	files, err := h.filesMentioning(c.names, nil, h.touched, h.known)
	if err != nil || len(files) == 0 {
		return false, err
	}
	ids := make([]int64, len(files))
	relinked := make(map[int64]bool, len(files))
	for i, fr := range files {
		ids[i] = h.known[fr.Rel].ID
		relinked[ids[i]] = true
		h.touched[fr.Rel] = true
	}
	maps.Copy(h.relinkedIDs, relinked)
	if err := h.markUpdate(ids, nil, nil); err != nil {
		return false, fmt.Errorf("mark files to link again: %w", err)
	}
	// Writing a file lists it.
	listed := func(f indexedFile) bool { return relinked[f.ID] }
	h.indexedFiles = slices.DeleteFunc(h.indexedFiles, listed)
	h.unwritten = slices.DeleteFunc(h.unwritten, listed)
	return true, h.writeBatches(files)
}

// reboundTypes returns the types of the edited files that have a base, mixin or
// field bound to another type than before, with the names of those fields.
func (h *harness) reboundTypes() (*changedSet, error) {
	c := newChangedSet()
	if h.typeLinksBefore == nil {
		return c, nil // a first scan, or one that writes every file
	}
	edited := slices.DeleteFunc(slices.Clone(h.changedFileIDs), func(id int64) bool { return h.relinkedIDs[id] })
	links, err := h.idx.TypeLinks(h.ctx, edited)
	if err != nil {
		return c, err
	}
	// An update that died may have written the new links of a file already, so
	// those of an unfinished file do not tell what its users were linked by.
	unfinished := map[int64]bool{}
	for _, f := range h.known {
		unfinished[f.ID] = f.Hash == ""
	}
	now := typeLinkSet(links)
	for _, pair := range [][2]map[sqlite.TypeLink]bool{{now, h.typeLinksBefore}, {h.typeLinksBefore, now}} {
		for l := range pair[0] {
			if !pair[1][l] && !h.relinkedTypes[l.Source] {
				c.types[l.Source] = true
			}
		}
	}
	for i := range h.pendingEdges {
		pe := &h.pendingEdges[i]
		if !isTypeLink(pe.Kind) {
			continue
		}
		if unfinished[pe.FileID] && !h.relinkedIDs[pe.FileID] && !h.relinkedTypes[pe.SourceQualified] {
			c.types[pe.SourceQualified] = true
		}
		if c.types[pe.SourceQualified] {
			c.names.add(pe.Field)
		}
	}
	return c, nil
}

func typeLinkSet(byFile map[int64][]sqlite.TypeLink) map[sqlite.TypeLink]bool {
	out := map[sqlite.TypeLink]bool{}
	for _, links := range byFile {
		for _, l := range links {
			out[l] = true
		}
	}
	return out
}
