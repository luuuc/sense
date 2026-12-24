package scan

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
	"github.com/luuuc/sense/internal/sqlite"
)

// relink.go keeps the links of untouched files right. A link is resolved by
// name against every symbol of the repo, so moving, adding, renaming or
// deleting a symbol can change what an untouched file links to. An update
// therefore compares the names its files declared before and after, and writes
// again, from their unchanged text, the files that mention one that differs.

// beginUpdate prepares the index for an update that writes the changed files
// and drops the gone ones. It returns the untouched files to write along with
// them. known holds every file of the index.
//
// In one transaction, before any other write, it removes the gone files and
// marks the others as unlinked, new ones included. An update that dies later
// leaves its marks, and the next one does those files again.
func (h *harness) beginUpdate(changed []*fileResult, gone []string, known map[string]sqlite.CachedFile) ([]*fileResult, error) {
	start := time.Now()
	defer func() { h.beginTime = time.Since(start) }()

	touched := make(map[string]bool, len(changed)+len(gone))
	for _, fr := range changed {
		touched[fr.Rel] = true
	}
	for _, rel := range gone {
		touched[rel] = true
	}
	relinked, err := h.filesToRelink(changed, gone, touched, known)
	if err != nil {
		return nil, err
	}

	for _, fr := range relinked {
		touched[fr.Rel] = true
	}
	h.touchedLanguages = map[string]bool{}
	for rel := range touched {
		if ex := extensionOf(rel); ex != nil {
			h.touchedLanguages[ex.Language()] = true
		}
	}

	h.known, h.touched = known, touched
	h.fileHashes, h.relinkedIDs = map[int64]string{}, map[int64]bool{}
	var marked []int64
	var added []*fileResult
	for _, fr := range slices.Concat(changed, relinked) {
		f, ok := known[fr.Rel]
		if !ok {
			added = append(added, fr)
			continue
		}
		marked = append(marked, f.ID)
		if fr.Relinked {
			h.relinkedIDs[f.ID] = true
		} else {
			// Kept if the write fails: the file still reads as changed.
			h.fileHashes[f.ID] = f.Hash
		}
	}
	if len(known) == 0 {
		return relinked, nil // a first scan: nothing to mark, and a full scan finds every file
	}
	if err := h.markUpdate(marked, added, gone); err != nil {
		return nil, fmt.Errorf("begin update: %w", err)
	}
	return relinked, nil
}

// markUpdate blanks the hash of the marked files, adds the new ones without a
// hash, and removes the gone ones, all or nothing.
func (h *harness) markUpdate(marked []int64, added []*fileResult, gone []string) error {
	return h.idx.InTx(h.ctx, func() error {
		if err := h.idx.MarkUnlinked(h.ctx, marked); err != nil {
			return err
		}
		for _, fr := range added {
			row := &model.File{Path: fr.Rel, Language: fr.Language, IndexedAt: h.startedAt.UTC()}
			if _, err := h.idx.WriteFile(h.ctx, row); err != nil {
				return err
			}
		}
		for _, rel := range gone {
			// FK CASCADE removes the file's symbols and their edges, after
			// DeleteFile detaches cross-file parent links into them.
			if err := h.idx.DeleteFile(h.ctx, rel); err != nil {
				return err
			}
		}
		return nil
	})
}

// filesToRelink parses the untouched files whose links the update can change.
func (h *harness) filesToRelink(changed []*fileResult, gone []string, touched map[string]bool, known map[string]sqlite.CachedFile) ([]*fileResult, error) {
	c, err := h.changesOf(changed, gone, known)
	if err != nil {
		return nil, err
	}
	linked, err := h.linkedToMoved(c.moved)
	if err != nil {
		return nil, err
	}
	relinked, err := h.filesMentioning(c.names, linked, touched, known)
	if err != nil {
		return nil, err
	}
	names, err := h.newlyBased(relinked, c.gained)
	if err != nil {
		return nil, err
	}
	for _, fr := range relinked {
		touched[fr.Rel] = true
	}
	more, err := h.filesMentioning(names, nil, touched, known)
	return append(relinked, more...), err
}

// keepHashes notes the hashes to store for files just written, in the order
// they were written.
func (h *harness) keepHashes(files []indexedFile, results []*fileResult) {
	if h.fileHashes == nil {
		h.fileHashes = make(map[int64]string, len(files))
	}
	for i, f := range files {
		h.fileHashes[f.ID] = results[i].Hash
	}
}

// finishUpdate marks the files of this update as linked. It runs once every
// link is written.
func (h *harness) finishUpdate() error {
	if len(h.fileHashes) == 0 {
		return nil
	}
	err := h.idx.InTx(h.ctx, func() error { return h.idx.SetFileHashes(h.ctx, h.fileHashes) })
	if err != nil {
		return fmt.Errorf("finish update: %w", err)
	}
	return nil
}

// unfinished lists the files an interrupted update left marked, without those
// this one already covers. One missing on disk waits for a full scan, which
// decides on deletions.
func unfinished(root string, known map[string]sqlite.CachedFile, covered ...[]string) []string {
	var out []string
	for rel, f := range known {
		if f.Hash != "" || slices.ContainsFunc(covered, func(c []string) bool { return slices.Contains(c, rel) }) {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, rel)); err == nil {
			out = append(out, rel)
		}
	}
	slices.Sort(out)
	return out
}

// changedSet is what an update changes for the files it does not touch.
type changedSet struct {
	// names are those whose meaning differs.
	names nameSet
	// types are those whose members are looked up along another path.
	types map[string]bool
	// lost and gained list where the update removes and adds each symbol.
	lost, gained map[sqlite.DeclaredSymbol][]string
	// moved are the symbols that only changed place.
	moved []movedSymbol
	// swift says the repo has Swift files. An extension finds its type by the
	// nearest folder, so there the place of a type matters.
	swift bool
}

type movedSymbol struct{ name, from, to string }

func newChangedSet() *changedSet {
	return &changedSet{
		names: newNameSet(), types: map[string]bool{},
		lost: map[sqlite.DeclaredSymbol][]string{}, gained: map[sqlite.DeclaredSymbol][]string{},
	}
}

func (c *changedSet) addSymbol(s sqlite.DeclaredSymbol) {
	c.names.add(s.Qualified)
	c.names.addRoutes(s.Qualified)
	if isType(s.Kind) {
		c.types[s.Qualified] = true
	}
}

func isType(kind string) bool {
	k := model.SymbolKind(kind)
	return k == model.KindClass || k == model.KindModule || k == model.KindInterface || k == model.KindType
}

// changesOf returns what the update changes: the symbols the files gain, lose
// or move, and the types whose bases, mixins or fields change, with every type
// below them.
func (h *harness) changesOf(changed []*fileResult, gone []string, known map[string]sqlite.CachedFile) (*changedSet, error) {
	c := newChangedSet()
	var ids []int64
	for _, fr := range changed {
		if f, ok := known[fr.Rel]; ok {
			ids = append(ids, f.ID)
		}
	}
	for _, rel := range gone {
		if f, ok := known[rel]; ok {
			ids = append(ids, f.ID)
		}
	}
	if len(ids) == len(known) {
		return c, nil // every indexed file is written again anyway
	}
	before, err := h.idx.DeclaredSymbols(h.ctx, ids)
	if err != nil {
		return c, err
	}
	for _, fr := range changed {
		c.addDeclared(fr, before[known[fr.Rel].ID])
	}
	for _, rel := range gone {
		for _, s := range before[known[rel].ID] {
			c.lost[s] = append(c.lost[s], rel)
		}
	}
	for rel := range known {
		c.swift = c.swift || strings.HasSuffix(rel, ".swift")
	}
	c.splitMoved()
	if err := h.addForwarded(c, changed, gone, known); err != nil {
		return c, err
	}
	if err := h.addChangedTypes(c, changed, ids); err != nil {
		return c, err
	}
	return c, h.addTypeNames(c)
}

// addDeclared adds the symbols the file gains or loses.
func (c *changedSet) addDeclared(fr *fileResult, before []sqlite.DeclaredSymbol) {
	old := make(map[sqlite.DeclaredSymbol]bool, len(before))
	for _, s := range before {
		old[s] = true
	}
	now := make(map[sqlite.DeclaredSymbol]bool, len(fr.Symbols))
	for _, s := range fr.Symbols {
		d := sqlite.DeclaredSymbol{Name: s.Name, Qualified: s.Qualified, Kind: string(s.Kind)}
		if !old[d] && !now[d] {
			c.gained[d] = append(c.gained[d], fr.Rel)
		}
		now[d] = true
	}
	for s := range old {
		if !now[s] {
			c.lost[s] = append(c.lost[s], fr.Rel)
		}
	}
}

// splitMoved sorts the lost and gained symbols into moved ones and ones whose
// name changes meaning.
func (c *changedSet) splitMoved() {
	for s, from := range c.lost {
		to := c.gained[s]
		if len(from) == 1 && len(to) == 1 && movesFreely(from[0], to[0]) && (!c.swift || !isType(s.Kind)) {
			c.moved = append(c.moved, movedSymbol{s.Name, from[0], to[0]})
			delete(c.gained, s)
			continue
		}
		c.addSymbol(s)
	}
	for s := range c.gained {
		c.addSymbol(s)
	}
}

// movesFreely reports whether a symbol that goes from one file to the other is
// found by the same files as before: the resolver looks at the place of a
// symbol only to keep languages apart, tests out of production code, and Django
// models ahead of other classes.
func movesFreely(from, to string) bool {
	a, b := extensionOf(from), extensionOf(to)
	if a == nil || b == nil || a.Language() != b.Language() || bindsByImport(a.Language()) {
		return false
	}
	if a.Language() == "python" && resolve.IsDjangoModelPath(from) != resolve.IsDjangoModelPath(to) {
		return false
	}
	return resolve.IsTestPath(from) == resolve.IsTestPath(to)
}

// bindsByImport reports whether the resolver goes through a file's imports or
// place, not only through names, for this language.
func bindsByImport(language string) bool {
	switch language {
	case "csharp", "go", "javascript", "kotlin", "rust", "swift", "tsx", "typescript":
		return true
	}
	return false
}

// linkedToMoved returns the files whose links a move can change: those that
// link to the symbol, and, as the first file wins among symbols of the same
// name, those that link to one it now comes before.
func (h *harness) linkedToMoved(moved []movedSymbol) (map[int64]bool, error) {
	out := map[int64]bool{}
	for _, m := range moved {
		ids, err := h.idx.FilesLinkedTo(h.ctx, m.name, m.from, m.to)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			out[id] = true
		}
	}
	return out, nil
}

// addChangedTypes adds the types of the changed files whose bases, mixins or
// fields differ from what the index holds.
func (h *harness) addChangedTypes(c *changedSet, changed []*fileResult, ids []int64) error {
	before, err := h.idx.TypeLinks(h.ctx, ids)
	if err != nil {
		return err
	}
	h.typeLinksBefore = typeLinkSet(before)
	var targets []string
	for _, fr := range changed {
		for _, e := range fr.Edges {
			if isTypeLink(e.Kind) {
				targets = append(targets, lastWord(e.TargetQualified))
			}
		}
	}
	symbols, err := h.idx.QualifiedNames(h.ctx, targets)
	if err != nil {
		return err
	}
	for _, fr := range changed {
		for _, s := range fr.Symbols {
			w := lastWord(s.Qualified)
			symbols[w] = append(symbols[w], s.Qualified)
		}
	}
	canBind := func(language string, e extract.EmittedEdge) bool {
		return canBind(language, e.SourceQualified, e.TargetQualified, symbols[lastWord(e.TargetQualified)]) &&
			!h.importsOutside(language, e)
	}
	c.addTypeLinks(changed, before, canBind)
	return nil
}

// addTypeLinks adds the types whose links differ from before. It compares over
// the whole update, as a type may have moved from one file to another.
func (c *changedSet) addTypeLinks(changed []*fileResult, before map[int64][]sqlite.TypeLink, canBind func(language string, e extract.EmittedEdge) bool) {
	old := map[sqlite.TypeLink]bool{}
	for _, links := range before {
		for _, l := range links {
			l.Target = lastWord(l.Target)
			old[l] = true
		}
	}
	now := map[sqlite.TypeLink]bool{}
	for _, fr := range changed {
		for _, e := range fr.Edges {
			if !isTypeLink(e.Kind) {
				continue
			}
			l := sqlite.TypeLink{Source: e.SourceQualified, Kind: e.Kind, Target: lastWord(e.TargetQualified)}
			now[l] = true
			// A base the index never bound (a framework class) is missing from
			// it on every edit. Only one that can bind counts.
			if !old[l] && canBind(fr.Language, e) {
				c.types[l.Source] = true
				c.names.add(e.Field)
			}
		}
	}
	for l := range old {
		if !now[l] {
			c.types[l.Source] = true
		}
	}
}

// canBind reports whether a type link written as target inside source can bind
// to one of the symbols with its last word. The resolver takes the name as
// written, alone or in a scope around source. Languages that go through their
// imports can reach any of them.
func canBind(language, source, target string, symbols []string) bool {
	if bindsByImport(language) {
		return len(symbols) > 0
	}
	target = strings.TrimLeft(target, `:.\`)
	return slices.ContainsFunc(symbols, func(s string) bool {
		scope, ok := strings.CutSuffix(s, target)
		return ok && strings.HasPrefix(source, scope)
	})
}

// addTypeNames adds the names of the changed types and of every type below them.
func (h *harness) addTypeNames(c *changedSet) error {
	if len(c.types) == 0 {
		return nil
	}
	if err := h.addSubtypes(c.types); err != nil {
		return err
	}
	if h.relinkedTypes == nil {
		h.relinkedTypes = map[string]bool{}
	}
	for t := range c.types {
		h.relinkedTypes[t] = true
		c.names.add(t)
	}
	return nil
}

// newlyBased returns the names of the types in files that have one of the
// gained symbols as base, mixin or field, with every type below them. The index
// holds no such link while the base is missing, so only the text tells.
func (h *harness) newlyBased(files []*fileResult, gained map[sqlite.DeclaredSymbol][]string) (nameSet, error) {
	bases := newNameSet()
	for s := range gained {
		bases.add(s.Qualified)
	}
	c := newChangedSet()
	for _, fr := range files {
		for _, e := range fr.Edges {
			if isTypeLink(e.Kind) && bases.exact[lastWord(e.TargetQualified)] {
				c.types[e.SourceQualified] = true
				c.names.add(e.Field)
			}
		}
	}
	return c.names, h.addTypeNames(c)
}

func isTypeLink(k model.EdgeKind) bool {
	return k == model.EdgeInherits || k == model.EdgeIncludes || k == model.EdgeComposes
}

// addSubtypes adds to types every type that inherits from or includes one.
func (h *harness) addSubtypes(types map[string]bool) error {
	refs, err := h.idx.SymbolRefs(h.ctx)
	if err != nil {
		return err
	}
	qualified := make(map[int64]string, len(refs))
	for _, r := range refs {
		qualified[r.ID] = r.Qualified
	}
	below := map[string][]string{}
	for _, kind := range []model.EdgeKind{model.EdgeInherits, model.EdgeIncludes} {
		edges, err := h.idx.EdgesOfKind(h.ctx, kind)
		if err != nil {
			return err
		}
		for _, e := range edges {
			if e.SourceID != nil {
				base := qualified[e.TargetID]
				below[base] = append(below[base], qualified[*e.SourceID])
			}
		}
	}
	queue := make([]string, 0, len(types))
	for t := range types {
		queue = append(queue, t)
	}
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		for _, sub := range below[t] {
			if !types[sub] {
				types[sub] = true
				queue = append(queue, sub)
			}
		}
	}
	return nil
}

// filesMentioning parses the indexed files, other than the touched ones, that
// are linked, by id, or have a link one of names can change. A file whose text
// is no longer the indexed one is left to its own update.
func (h *harness) filesMentioning(names nameSet, linked map[int64]bool, touched map[string]bool, known map[string]sqlite.CachedFile) ([]*fileResult, error) {
	var rels, search []string
	for rel, f := range known {
		switch {
		case touched[rel] || f.Hash == "":
		case linked[f.ID]:
			rels = append(rels, rel)
		default:
			search = append(search, rel)
		}
	}
	found, err := h.searchFiles(search, names)
	if err != nil {
		return nil, err
	}
	rels = append(rels, found...)
	slices.Sort(rels)
	entries := make([]walkEntry, len(rels))
	for i, rel := range rels {
		entries[i] = walkEntry{filepath.Join(h.root, rel), rel}
	}
	parsed, err := h.parseAllFiles(entries, nil)
	if err != nil {
		return nil, err
	}
	var out []*fileResult
	for _, fr := range parsed {
		if fr == nil || fr.Hash == "" || fr.Hash != known[fr.Rel].Hash {
			continue
		}
		if linked[known[fr.Rel].ID] || names.canChange(fr) {
			fr.Relinked = true
			out = append(out, fr)
		}
	}
	return out, nil
}

// searchFiles returns the files whose text mentions one of names.
func (h *harness) searchFiles(rels []string, names nameSet) ([]string, error) {
	if len(names.exact) == 0 {
		return nil, nil
	}
	hit := make([]bool, len(rels))
	g, ctx := errgroup.WithContext(h.ctx)
	g.SetLimit(runtime.NumCPU())
	for i, rel := range rels {
		g.Go(func() error {
			source, err := os.ReadFile(filepath.Join(h.root, rel))
			hit[i] = err == nil && names.mentionedIn(source, foldsNames(rel))
			return ctx.Err()
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	var out []string
	for i, rel := range rels {
		if hit[i] {
			out = append(out, rel)
		}
	}
	return out, nil
}
