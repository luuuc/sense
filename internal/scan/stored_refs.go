package scan

import (
	"bytes"
	"compress/flate"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

// stored_refs.go keeps the references of each file in the index as extracted,
// before the resolver binds them. An update that adds a method reads those of
// every file that names it: on a large repo, thousands of files to parse again.

// storedRefs is what linking a file takes.
type storedRefs struct {
	Symbols []storedSymbol
	Edges   []extract.EmittedEdge
	// Usings are those of every edge, which share them.
	Usings []extract.Using
}

type storedSymbol struct {
	Qualified, Parent string
	Kind              model.SymbolKind
}

// storedFile is an indexed file read back from the index.
type storedFile struct {
	id int64
	fr *fileResult
	// symbolIDs are the ids of fr.Symbols; see findSymbols.
	symbolIDs []int64
	refs      []pendingEdge
}

// storeRefs keeps the references of a file just written.
func (h *harness) storeRefs(fileID int64, fr *fileResult) error {
	if err := h.idx.SetFileRefs(h.ctx, fileID, fr.Hash, encodeRefs(fr)); err != nil {
		return fmt.Errorf("store references: %w", err)
	}
	return nil
}

// encodeRefs returns nothing for a file that is not UTF-8, whose names JSON would
// alter. An update parses that one again.
func encodeRefs(fr *fileResult) []byte {
	if !utf8.Valid(fr.Source) {
		return []byte{}
	}
	refs := storedRefs{Symbols: make([]storedSymbol, len(fr.Symbols)), Edges: make([]extract.EmittedEdge, len(fr.Edges))}
	for i, s := range fr.Symbols {
		refs.Symbols[i] = storedSymbol{s.Qualified, s.ParentQualified, s.Kind}
	}
	for i, e := range fr.Edges {
		refs.Usings, e.Usings = e.Usings, nil
		refs.Edges[i] = e
	}
	// Neither memory nor these types can fail. What cannot be decoded is parsed
	// again anyway; see loadStored.
	var out bytes.Buffer
	w := refsWriters.Get().(*flate.Writer)
	w.Reset(&out)
	_ = json.NewEncoder(w).Encode(refs)
	_ = w.Close()
	refsWriters.Put(w)
	return out.Bytes()
}

// refsWriters hands out compressors to use again: a new one costs more than
// compressing a file's references does.
var refsWriters = sync.Pool{New: func() any {
	w, _ := flate.NewWriter(nil, flate.DefaultCompression)
	return w
}}

func decodeRefs(data []byte) (*fileResult, error) {
	var refs storedRefs
	if err := json.NewDecoder(flate.NewReader(bytes.NewReader(data))).Decode(&refs); err != nil {
		return nil, err
	}
	fr := &fileResult{Symbols: make([]extract.EmittedSymbol, len(refs.Symbols)), Edges: refs.Edges}
	for i, s := range refs.Symbols {
		fr.Symbols[i] = extract.EmittedSymbol{Qualified: s.Qualified, ParentQualified: s.Parent, Kind: s.Kind}
	}
	for i := range fr.Edges {
		fr.Edges[i].Usings = refs.Usings
	}
	return fr, nil
}

// loadStored reads files back from the index. It returns those that keep accepts,
// and the paths of those the index does not hold whole.
func (h *harness) loadStored(rels []string, known map[string]sqlite.CachedFile, keep func(*fileResult) bool) ([]*storedFile, []string, error) {
	ids := make([]int64, len(rels))
	for i, rel := range rels {
		ids[i] = known[rel].ID
	}
	data, err := h.idx.FileRefs(h.ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	read := make([]*storedFile, len(rels))
	var g errgroup.Group
	g.SetLimit(runtime.NumCPU())
	for i, rel := range rels {
		refs, ok := data[ids[i]]
		ex := extensionOf(rel) // nil for a language this version does not read
		if !ok || ex == nil || refs.Hash != known[rel].Hash {
			continue
		}
		g.Go(func() error {
			// Damaged data is as good as none: the text is still there.
			if fr, err := decodeRefs(refs.Data); err == nil {
				fr.Rel, fr.Language, fr.Hash = rel, ex.Language(), refs.Hash
				read[i] = &storedFile{id: ids[i], fr: fr}
			}
			return nil
		})
	}
	_ = g.Wait()
	var files []*storedFile
	var missing []string
	for i, f := range read {
		if f == nil {
			missing = append(missing, rels[i])
		} else if keep(f.fr) {
			files = append(files, f)
		}
	}
	files, incomplete, err := h.findSymbols(files)
	return files, append(missing, incomplete...), err
}

// findSymbols gives the files the ids of their symbols, and returns those whose
// symbols are all in the index, and the paths of the others.
func (h *harness) findSymbols(files []*storedFile) ([]*storedFile, []string, error) {
	ids := make([]int64, len(files))
	for i, f := range files {
		ids[i] = f.id
	}
	idOf, err := h.idx.SymbolIDs(h.ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	var found []*storedFile
	var missing []string
	for _, f := range files {
		f.symbolIDs = make([]int64, len(f.fr.Symbols))
		for i, s := range f.fr.Symbols {
			f.symbolIDs[i] = idOf[f.id][s.Qualified]
		}
		if slices.Contains(f.symbolIDs, 0) {
			missing = append(missing, f.fr.Rel)
		} else {
			found = append(found, f)
		}
	}
	return found, missing, nil
}

// pendingLinks returns the references of a file for the resolver, and its symbols
// whose parent is in another file. ids are those of fr.Symbols.
func pendingLinks(fileID int64, fr *fileResult, ids []int64) ([]pendingEdge, []pendingParent) {
	var parents []pendingParent
	idOf := make(map[string]int64, len(ids))
	parentOf := make(map[string]string, len(ids))
	for i, s := range fr.Symbols {
		if _, here := idOf[s.ParentQualified]; s.ParentQualified != "" && !here {
			parents = append(parents, pendingParent{
				SymbolID:        ids[i],
				ParentQualified: s.ParentQualified,
				FileID:          fileID,
				Dir:             filepath.Dir(fr.Rel),
				AnyDir:          fr.Language == "swift" || fr.Language == "dart",
			})
		}
		idOf[s.Qualified] = ids[i]
		parentOf[s.Qualified] = s.ParentQualified
	}
	refs := make([]pendingEdge, len(fr.Edges))
	for i, e := range fr.Edges {
		refs[i] = pendingEdge{
			SourceID:              idOf[e.SourceQualified],
			SourceQualified:       e.SourceQualified,
			SourceParentQualified: parentOf[e.SourceQualified],
			TargetName:            e.TargetQualified,
			Kind:                  e.Kind,
			FileID:                fileID,
			Line:                  e.Line,
			Confidence:            e.Confidence,
			TargetImportPath:      e.TargetImportPath,
			TargetInPackage:       e.TargetInPackage,
			Field:                 e.Field,
			FieldChain:            e.FieldChain,
			Labels:                e.Labels,
			Usings:                e.Usings,
		}
	}
	return refs, parents
}
