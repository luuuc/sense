package scan

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

// field_types.go builds the field table (type name → field name → held type)
// that Rust and Swift FieldChain edges walk (resolve/rust.go, resolve/swift.go):
// a Rust handler's `app.orders.insert()` binds OrderRepo::insert because
// AppState's `orders` field holds an OrderRepo.
//
// The table must be whole on every scan, or a rescan that re-extracts only the
// handler would bind differently from a fresh scan. Fresh composes edges carry
// their field; persisted ones do not (the schema has no column for it), so for
// a file this scan did not re-extract the field name is read back from the
// declaration line the edge already points at.

// fieldDecls match a field declaration line, by language:
// `pub(crate) orders: Arc<dyn OrderRepo>,` and `@State private var orders =
// OrderRepo()` both give "orders".
var fieldDecls = map[string]*regexp.Regexp{
	"rust":  regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*:`),
	"swift": regexp.MustCompile("\\b(?:var|let)\\s+`?([A-Za-z_][A-Za-z0-9_]*)"),
}

// swiftNonOwning matches the declaration line of a property that keeps nothing
// alive. Its edge is a `references`, which a type also has for other reasons,
// so the line has to say it is one of these.
var swiftNonOwning = regexp.MustCompile(`^[^=/]*\b(?:weak|unowned)\b[^=/]*\b(?:var|let)\s`)

// fieldTable collects holder/field/type triples; a field two same-named
// structs declare with different types is dropped, because the walk cannot
// tell which struct it is on.
type fieldTable struct {
	fields   map[string]map[string]string
	conflict map[[2]string]bool
}

func (t *fieldTable) add(holder, field, typ string) {
	holder, typ = lastPathSegment(holder), lastPathSegment(typ)
	if t.fields[holder] == nil {
		t.fields[holder] = map[string]string{}
	}
	if prev, seen := t.fields[holder][field]; seen && prev != typ {
		t.conflict[[2]string{holder, field}] = true
	}
	t.fields[holder][field] = typ
}

// buildFieldTypes returns the table, or nil when no pending edge walks one.
func (h *harness) buildFieldTypes(refs []model.SymbolRef, ix *resolve.Index) (map[string]map[string]string, error) {
	if !h.hasFieldChains(ix) {
		return nil, nil
	}
	t := &fieldTable{fields: map[string]map[string]string{}, conflict: map[[2]string]bool{}}
	for pe := range h.refsAtHand() {
		if pe.Field != "" {
			t.add(pe.SourceQualified, pe.Field, pe.TargetName)
		}
	}
	if err := h.addPersistedFields(t, refs); err != nil {
		return nil, err
	}
	for k := range t.conflict {
		delete(t.fields[k[0]], k[1])
	}
	return t.fields, nil
}

// hasFieldChains leaves out Go and Java, which have their own tables.
func (h *harness) hasFieldChains(ix *resolve.Index) bool {
	for pe := range h.refsAtHand() {
		if pe.FieldChain != "" && !ix.IsJavaFile(pe.FileID) && !ix.IsGoFile(pe.FileID) {
			return true
		}
	}
	return false
}

// addPersistedFields adds the field edges of files this scan did not
// re-extract. Their fresh counterparts are in pendingEdges already.
func (h *harness) addPersistedFields(t *fieldTable, refs []model.SymbolRef) error {
	edges, err := h.persistedFieldEdges()
	if err != nil {
		return err
	}
	atHand := h.filesAtHand()
	byID := make(map[int64]model.SymbolRef, len(refs))
	for _, r := range refs {
		byID[r.ID] = r
	}
	lines := map[int64][]string{}
	for _, e := range edges {
		if e.SourceID == nil || e.Line == nil || atHand[e.FileID] {
			continue
		}
		holder, ok := byID[*e.SourceID]
		if !ok || fieldDecls[holder.Language] == nil {
			continue
		}
		if e.Kind == model.EdgeReferences && !h.nonOwningAt(lines, holder, *e.Line) {
			continue
		}
		if field := h.fieldAt(lines, holder, *e.Line); field != "" {
			t.add(holder.Qualified, field, byID[e.TargetID].Qualified)
		}
	}
	return nil
}

// persistedFieldEdges loads the edges a field declaration may have written:
// composes, and references when there is Swift to have weak properties.
func (h *harness) persistedFieldEdges() ([]model.Edge, error) {
	edges, err := h.idx.EdgesOfKind(h.ctx, model.EdgeComposes)
	if err != nil {
		return nil, fmt.Errorf("load composes edges for the field table: %w", err)
	}
	if !h.hasSwift() {
		return edges, nil
	}
	refs, err := h.idx.EdgesOfKind(h.ctx, model.EdgeReferences)
	if err != nil {
		return nil, fmt.Errorf("load references edges for the field table: %w", err)
	}
	return append(edges, refs...), nil
}

// nonOwningAt reports whether line of the holder's file declares a weak or
// unowned Swift property.
func (h *harness) nonOwningAt(cache map[int64][]string, holder model.SymbolRef, line int) bool {
	return holder.Language == "swift" && swiftNonOwning.MatchString(h.lineAt(cache, holder, line))
}

// fieldAt reads the field name on line (1-based) of the holder's file. A line
// that is not a field declaration gives "".
func (h *harness) fieldAt(cache map[int64][]string, holder model.SymbolRef, line int) string {
	if m := fieldDecls[holder.Language].FindStringSubmatch(h.lineAt(cache, holder, line)); m != nil {
		return m[1]
	}
	return ""
}

// lineAt reads a line (1-based) of the holder's file, caching each file's
// lines. An unreadable file or a line past its end gives "".
func (h *harness) lineAt(cache map[int64][]string, holder model.SymbolRef, line int) string {
	src, ok := cache[holder.FileID]
	if !ok {
		data, _ := os.ReadFile(filepath.Join(h.root, holder.Path))
		src = strings.Split(string(data), "\n")
		cache[holder.FileID] = src
	}
	if line < 1 || line > len(src) {
		return ""
	}
	return src[line-1]
}

func lastPathSegment(name string) string {
	if i := strings.LastIndex(name, "::"); i >= 0 {
		return name[i+2:]
	}
	return name
}
