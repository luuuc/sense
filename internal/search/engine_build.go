package search

import (
	"context"
	"errors"
	"fmt"

	"github.com/luuuc/sense/internal/config"
	"github.com/luuuc/sense/internal/embed"
	"github.com/luuuc/sense/internal/sqlite"
)

// BuildEngine returns the search engine over an index, the one the CLI, the
// MCP server and the benchmark harness share. It loads nothing: the first
// search reads the vectors, then opens the bundled model if there are any, so
// a session that never searches pays for neither. Callers must Close it.
func BuildEngine(adapter *sqlite.Adapter, dir string) *Engine {
	e := NewEngine(adapter, nil, nil)
	if config.IsEmbeddingsEnabled(dir) {
		e.vectorsOutdated = true
		e.openEmbedder = func() (embed.Embedder, error) { return embed.NewBundledEmbedder(0) }
	}
	return e
}

// ReloadVectors makes the next search read the vectors from the index again.
// Call it when embeddings were written. Safe for concurrent use with Search.
func (e *Engine) ReloadVectors() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.vectorsOutdated = true
}

// Load does now what the first search would do, and reports whether search by
// meaning is available.
func (e *Engine) Load(ctx context.Context) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.load(ctx)
}

// Close releases the model, if a search opened it. A search that comes later
// goes by keyword.
func (e *Engine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	embedder := e.embedder
	e.embedder, e.openEmbedder = nil, nil
	if embedder == nil {
		return nil
	}
	return embedder.Close()
}

// load reads outdated vectors and opens the model once there are vectors to
// search. What fails is tried again by the next search. The caller holds mu.
func (e *Engine) load(ctx context.Context) (bool, error) {
	if e.vectorsOutdated {
		embeddings, err := e.adapter.LoadEmbeddings(ctx)
		if err != nil {
			return false, fmt.Errorf("load embeddings: %w", err)
		}
		e.vectors = BuildFlatIndex(embeddings)
		e.vectorsOutdated = false
	}
	if e.vectors == nil || e.vectors.Len() == 0 {
		return false, nil
	}
	if err := e.openModel(); err != nil {
		return false, err
	}
	return e.embedder != nil, nil
}

// embedQueries returns the vector index and one vector per query, or a nil
// index when only keyword search is available. The lock is held throughout,
// because the model cannot embed two searches at once.
func (e *Engine) embedQueries(ctx context.Context, queries []string) (VectorIndex, [][]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if ok, err := e.load(ctx); !ok || err != nil {
		return nil, nil, err
	}
	inputs := make([]embed.EmbedInput, len(queries))
	for i, q := range queries {
		inputs[i] = embed.EmbedInput{Snippet: q}
	}
	vecs, err := e.embedder.Embed(ctx, inputs)
	return e.vectors, vecs, err
}

// Embedder returns the engine's model for others to embed with. It opens the
// model when first used, takes turns with the searches, and stays open when
// closed: the engine closes it.
func (e *Engine) Embedder() embed.Embedder { return sharedModel{e} }

type sharedModel struct{ e *Engine }

func (m sharedModel) Embed(ctx context.Context, inputs []embed.EmbedInput) ([][]float32, error) {
	m.e.mu.Lock()
	defer m.e.mu.Unlock()
	if err := m.e.openModel(); err != nil {
		return nil, err
	}
	if m.e.embedder == nil {
		return nil, errors.New("search: no embedding model")
	}
	return m.e.embedder.Embed(ctx, inputs)
}

func (m sharedModel) Close() error { return nil }

// openModel opens the model unless it is open or there is none. The caller
// holds mu.
func (e *Engine) openModel() error {
	if e.embedder != nil || e.openEmbedder == nil {
		return nil
	}
	embedder, err := e.openEmbedder()
	if err != nil {
		return fmt.Errorf("open embedding model: %w", err)
	}
	e.embedder = embedder
	return nil
}
