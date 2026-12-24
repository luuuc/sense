package scan

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/luuuc/sense/internal/embed"
	"github.com/luuuc/sense/internal/sqlite"
)

const maxEmbedWorkers = 4

const embedChunkSize = 512

// embedPool fans out symbol batches across N embedders. The slice
// holds the embed.Embedder interface (rather than *ONNXEmbedder)
// so tests can substitute fakes and exercise the parallel path
// without spinning up ONNX.
type embedPool struct {
	embedders []embed.Embedder
	workers   int
}

// embedderFactory constructs one embedder configured for threads intra-op
// threads. It is the seam that keeps ONNX out of the scan pipeline's tests:
// production wires defaultEmbedderFactory (the bundled ONNX model); a test
// substitutes a fake via SetEmbedderFactory (see export_test.go).
type embedderFactory func(threads int) (embed.Embedder, error)

// defaultEmbedderFactory is the production embedder: the ONNX model bundled in
// the binary. It is a package var, not a hard call, so the export_test.go seam
// can swap it for a fake without widening any exported surface. Mutated only by
// SetEmbedderFactory (with t.Cleanup restore); not safe to override under
// t.Parallel — the scan embedding tests run serially, which is why it can be a
// plain global rather than threaded through Options.
var defaultEmbedderFactory embedderFactory = func(threads int) (embed.Embedder, error) {
	return embed.NewBundledEmbedder(threads)
}

// embedPoolSizing decides the worker count and per-worker intra-op thread
// count from the available CPUs: half the cores, clamped to [2, maxEmbedWorkers],
// then threads split evenly across workers (at least one). Pure so the clamps
// can be exercised across CPU counts without depending on the test host.
func embedPoolSizing(ncpu int) (workers, threadsPerWorker int) {
	workers = ncpu / 2
	if workers < 2 {
		workers = 2
	}
	if workers > maxEmbedWorkers {
		workers = maxEmbedWorkers
	}
	threadsPerWorker = ncpu / workers
	if threadsPerWorker < 1 {
		threadsPerWorker = 1
	}
	return workers, threadsPerWorker
}

func newEmbedPool(newEmbedder embedderFactory) (*embedPool, error) {
	workers, threadsPerWorker := embedPoolSizing(runtime.NumCPU())

	embedders := make([]embed.Embedder, workers)
	for i := range embedders {
		emb, err := newEmbedder(threadsPerWorker)
		if err != nil {
			for j := 0; j < i; j++ {
				_ = embedders[j].Close()
			}
			return nil, fmt.Errorf("create embedder %d: %w", i, err)
		}
		embedders[i] = emb
	}
	return &embedPool{embedders: embedders, workers: workers}, nil
}

func (p *embedPool) embed(ctx context.Context, inputs []embed.EmbedInput) ([][]float32, error) {
	if len(inputs) == 0 {
		return nil, nil
	}

	batches := (len(inputs) + embed.BatchSize - 1) / embed.BatchSize
	workers := p.workers
	if workers > batches {
		workers = batches
	}
	if workers <= 1 {
		return p.embedders[0].Embed(ctx, inputs)
	}

	chunkSize := (len(inputs) + workers - 1) / workers
	type result struct {
		vecs [][]float32
		err  error
	}
	results := make([]result, workers)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		start := w * chunkSize
		if start >= len(inputs) {
			break
		}
		end := start + chunkSize
		if end > len(inputs) {
			end = len(inputs)
		}
		wg.Add(1)
		go func(idx int, chunk []embed.EmbedInput) {
			defer wg.Done()
			vecs, err := p.embedders[idx].Embed(ctx, chunk)
			if err != nil {
				results[idx] = result{err: err}
				cancel()
				return
			}
			results[idx] = result{vecs: vecs}
		}(w, inputs[start:end])
	}
	wg.Wait()

	all := make([][]float32, 0, len(inputs))
	for _, r := range results {
		if r.err != nil {
			return nil, r.err
		}
		all = append(all, r.vecs...)
	}
	return all, nil
}

func (p *embedPool) Close() error {
	var first error
	for _, emb := range p.embedders {
		if err := emb.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// migrateEmbeddingModel checks whether the stored embedding model
// matches the current binary's model. If they differ, it clears all
// embeddings so everything gets re-embedded with the new model on the
// next embed pass. Returns true if a migration occurred.
func (h *harness) migrateEmbeddingModel() (bool, error) {
	stored, err := h.idx.ReadMeta(h.ctx, "embedding_model")
	if err != nil {
		return false, fmt.Errorf("read embedding model: %w", err)
	}
	if stored == "" || stored == embed.ModelID {
		return false, nil
	}

	if err := h.idx.ClearEmbeddings(h.ctx); err != nil {
		return false, fmt.Errorf("clear embeddings: %w", err)
	}
	if err := h.idx.DeleteMeta(h.ctx, "embedding_model"); err != nil {
		return false, fmt.Errorf("delete embedding model meta: %w", err)
	}
	return true, nil
}

// EmbedPending generates embeddings for all symbols that lack them.
// Designed for the MCP server's background embedder — it constructs a
// minimal harness internally and clears the embedding watermark on success.
// Returns the number of symbols embedded. The caller rebuilds the in-memory
// vector index from the embeddings table afterward.
func EmbedPending(ctx context.Context, idx *sqlite.Adapter, root string) (int, error) {
	h := &harness{ctx: ctx, idx: idx, root: root, out: io.Discard, warn: io.Discard, progress: newProgress(io.Discard, true), newEmbedder: defaultEmbedderFactory}
	if err := h.embedSymbols(); err != nil || h.embedded == 0 {
		return h.embedded, err
	}
	if err := idx.DeleteMeta(ctx, "embedding_watermark"); err != nil {
		return h.embedded, fmt.Errorf("clear embedding watermark: %w", err)
	}
	return h.embedded, nil
}

// embedInputs assembles what the embedder needs for each symbol: its links, its
// file's path and its first lines, read from the source.
func (h *harness) embedInputs(syms []sqlite.EmbedSymbol) []embed.EmbedInput {
	h.extendMethodSnippets(syms)
	contextMap := h.buildContextMap(syms)
	paths, err := h.idx.FilePathsByIDs(h.ctx, uniqueFileIDs(syms))
	if err != nil {
		_, _ = fmt.Fprintf(h.warn, "warn: resolve file paths for embeddings: %v\n", err)
	}
	inputs := make([]embed.EmbedInput, len(syms))
	for i, s := range syms {
		inputs[i] = embed.EmbedInput{
			QualifiedName: s.Qualified,
			Kind:          s.Kind,
			Snippet:       s.Snippet,
			Context:       contextMap[s.ID],
			FilePath:      paths[s.FileID],
		}
	}
	return inputs
}

// embeddedTextHash is what sense_embedding_texts keeps of an input's text.
func embeddedTextHash(in embed.EmbedInput) string {
	return hashSource([]byte(embed.FormatContext(in)))
}

// writeEmbeddingChunk persists one chunk of vectors in a single transaction,
// each with a record of the text it was made from. outside is OutsideLinks'.
func writeEmbeddingChunk(ctx context.Context, idx indexStore, syms []sqlite.EmbedSymbol, inputs []embed.EmbedInput, vecs [][]float32, outside map[int64]int64) error {
	return idx.InTx(ctx, func() error {
		vector, err := idx.PrepareEmbeddingStmt(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = vector.Close() }()
		text, err := idx.PrepareEmbeddingTextStmt(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = text.Close() }()
		for j, vec := range vecs {
			id := syms[j].ID
			if _, err := vector.ExecContext(ctx, id, vectorToBlob(vec)); err != nil {
				return fmt.Errorf("write embedding symbol=%d: %w", id, err)
			}
			if _, err := text.ExecContext(ctx, id, embeddedTextHash(inputs[j]), outside[id]); err != nil {
				return fmt.Errorf("record embedded text symbol=%d: %w", id, err)
			}
		}
		return nil
	})
}

// dropOutdatedEmbeddings deletes the embeddings whose text this update changed,
// which leaves their symbols pending. The text lists a symbol's links, so it can
// change in files the update did not write. An embedding without a record of its
// text goes when its own file was edited.
func (h *harness) dropOutdatedEmbeddings() error {
	files, err := h.idx.FilesWithNewOutsideLinks(h.ctx)
	if err != nil {
		return err
	}
	written := make(map[int64]bool, len(h.changedFileIDs))
	for _, id := range h.changedFileIDs {
		written[id] = true
	}
	files = append(slices.DeleteFunc(files, func(id int64) bool { return written[id] }), h.changedFileIDs...)
	recorded, err := h.idx.EmbeddedTexts(h.ctx, files)
	if err != nil || len(recorded) == 0 {
		return err
	}
	syms, err := h.idx.SymbolsForFiles(h.ctx, files)
	if err != nil {
		return err
	}
	var outdated []int64
	syms = slices.DeleteFunc(syms, func(s sqlite.EmbedSymbol) bool {
		hash, embedded := recorded[s.ID]
		if embedded && hash == "" && written[s.FileID] && !h.relinkedIDs[s.FileID] {
			outdated = append(outdated, s.ID)
		}
		return hash == ""
	})
	for i, in := range h.embedInputs(syms) {
		if embeddedTextHash(in) != recorded[syms[i].ID] {
			outdated = append(outdated, syms[i].ID)
		}
	}
	h.outdated = len(outdated)
	return h.idx.InTx(h.ctx, func() error { return h.idx.DeleteEmbeddings(h.ctx, outdated) })
}

// embedSymbols is pass 3: generate embeddings for the symbols that have none.
// writeLinks has dropped the outdated ones, and FK CASCADE those of deleted
// symbols.
func (h *harness) embedSymbols() error {
	syms, err := h.idx.SymbolsWithoutEmbeddings(h.ctx)
	if err != nil {
		return fmt.Errorf("query pending symbols: %w", err)
	}
	if len(syms) == 0 {
		return nil
	}
	inputs := h.embedInputs(syms)
	outside, err := h.idx.OutsideLinks(h.ctx)
	if err != nil {
		return err
	}

	pool, err := newEmbedPool(h.newEmbedder)
	if err != nil {
		return fmt.Errorf("create embed pool: %w", err)
	}
	defer func() { _ = pool.Close() }()

	h.progress.setPhase("Embedding...", int64(len(inputs)))

	for i := 0; i < len(inputs); i += embedChunkSize {
		end := min(i+embedChunkSize, len(inputs))
		vecs, err := pool.embed(h.ctx, inputs[i:end])
		if err != nil {
			return fmt.Errorf("generate embeddings: %w", err)
		}
		if err := writeEmbeddingChunk(h.ctx, h.idx, syms[i:end], inputs[i:end], vecs, outside); err != nil {
			return fmt.Errorf("write embeddings: %w", err)
		}
		h.embedded += len(vecs)
		h.progress.current.Add(int64(len(vecs)))
	}

	if err := h.idx.WriteMeta(h.ctx, "embedding_model", embed.ModelID); err != nil {
		return fmt.Errorf("write embedding model meta: %w", err)
	}
	return nil
}

func uniqueFileIDs(syms []sqlite.EmbedSymbol) []int64 {
	seen := make(map[int64]bool, len(syms))
	ids := make([]int64, 0, len(syms))
	for _, s := range syms {
		if !seen[s.FileID] {
			seen[s.FileID] = true
			ids = append(ids, s.FileID)
		}
	}
	return ids
}

// buildContextMap calls ContextForFile for each unique file among the
// symbols and merges the results into a flat symbolID→context map.
func (h *harness) buildContextMap(syms []sqlite.EmbedSymbol) map[int64]string {
	seen := make(map[int64]bool)
	result := make(map[int64]string, len(syms))
	for _, s := range syms {
		if seen[s.FileID] {
			continue
		}
		seen[s.FileID] = true
		ctx, err := h.idx.ContextForFile(h.ctx, s.FileID)
		if err != nil {
			continue
		}
		for id, text := range ctx {
			result[id] = text
		}
	}
	return result
}

const maxBodyLines = 10

// extendMethodSnippets replaces single-line snippets for method/function
// symbols with the first N lines of the body read from source. Groups
// symbols by file to avoid re-reading the same file multiple times.
func (h *harness) extendMethodSnippets(syms []sqlite.EmbedSymbol) {
	byFile := make(map[int64][]int)
	for i := range syms {
		if syms[i].Kind == "method" || syms[i].Kind == "function" {
			byFile[syms[i].FileID] = append(byFile[syms[i].FileID], i)
		}
	}
	if len(byFile) == 0 {
		return
	}

	fileIDs := make([]int64, 0, len(byFile))
	for fid := range byFile {
		fileIDs = append(fileIDs, fid)
	}
	paths, err := h.idx.FilePathsByIDs(h.ctx, fileIDs)
	if err != nil {
		return
	}

	for fid, indices := range byFile {
		relPath, ok := paths[fid]
		if !ok {
			continue
		}
		absPath := filepath.Join(h.root, relPath)
		lines, err := readFileLines(absPath)
		if err != nil {
			continue
		}
		for _, i := range indices {
			s := &syms[i]
			start := s.LineStart - 1 // 0-indexed
			end := s.LineStart - 1 + maxBodyLines
			if end > s.LineEnd {
				end = s.LineEnd
			}
			if start < 0 || start >= len(lines) {
				continue
			}
			if end > len(lines) {
				end = len(lines)
			}
			s.Snippet = strings.Join(lines[start:end], "\n")
		}
	}
}

func readFileLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var lines []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	return lines, scanner.Err()
}

// vectorToBlob serializes a float32 slice to a little-endian byte slice.
func vectorToBlob(vec []float32) []byte {
	buf := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	return buf
}
