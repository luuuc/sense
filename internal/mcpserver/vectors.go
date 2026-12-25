package mcpserver

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"

	"github.com/luuuc/sense/internal/search"
	"github.com/luuuc/sense/internal/sqlite"
)

// vectors writes the embeddings that updates leave to write, and has the search
// engine read the ones that other processes wrote.
type vectors struct {
	dir     string
	index   *sqlite.Adapter // embeddings are written through it, updates are not
	engine  *search.Engine
	d       deps
	asked   chan struct{}
	pending atomic.Bool  // some symbols may lack an embedding
	version atomic.Value // that of the embeddings the engine was last told to read
}

func newVectors(ctx context.Context, dir string, engine *search.Engine, d deps) (*vectors, error) {
	index, err := d.openIndex(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("sense mcp: %w", err)
	}
	v := &vectors{dir: dir, index: index, engine: engine, d: d, asked: make(chan struct{}, 1)}
	v.version.Store("")
	return v, nil
}

// ask has the background embed what is pending.
func (v *vectors) ask() {
	v.pending.Store(true)
	select {
	case v.asked <- struct{}{}:
	default: // asked already
	}
}

func (v *vectors) embedWhenAsked(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-v.asked:
		}
		n, err := v.d.embedPending(ctx, v.index, v.dir)
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "sense mcp: background embed failed: %v\n", err)
		}
		if n > 0 {
			fmt.Fprintf(os.Stderr, "sense mcp: %d symbols embedded\n", n)
		}
	}
}

// prepareSearch embeds a few pending symbols, so that a function written just
// now is found by meaning, and has the engine read what was embedded since the
// last search. When it fails, search does without.
func (v *vectors) prepareSearch(ctx context.Context) {
	if err := v.embedFew(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "sense mcp: embed before search: %v\n", err)
	}
	version, err := v.index.ReadMeta(ctx, sqlite.EmbeddingsVersionKey)
	if err == nil && v.version.Swap(version) != version {
		v.engine.ReloadVectors()
	}
}

func (v *vectors) embedFew(ctx context.Context) error {
	if !v.pending.Load() {
		return nil
	}
	v.pending.Store(false) // before counting: an update may ask again meanwhile
	left, err := v.d.embedBeforeSearch(ctx, v.index, v.dir, v.engine.Embedder())
	if left || err != nil {
		v.pending.Store(true)
	}
	return err
}
