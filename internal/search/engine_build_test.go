package search_test

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/embed"
	"github.com/luuuc/sense/internal/embed/embedtest"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/search"
	"github.com/luuuc/sense/internal/sqlite"
)

func openEngineTestDB(t *testing.T) (*sqlite.Adapter, string) {
	t.Helper()
	dir := t.TempDir()
	a, err := sqlite.Open(context.Background(), filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatalf("open adapter: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a, dir
}

func seedSymbol(t *testing.T, a *sqlite.Adapter, name string) int64 {
	t.Helper()
	ctx := context.Background()
	fid, err := a.WriteFile(ctx, &model.File{
		Path: "app/" + name + ".go", Language: "go",
		Hash: "h-" + name, Symbols: 1, IndexedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("write file: %v", err)
	}
	sid, err := a.WriteSymbol(ctx, &model.Symbol{
		FileID: fid, Name: name, Qualified: "pkg." + name,
		Kind: "function", LineStart: 1, LineEnd: 2,
	})
	if err != nil {
		t.Fatalf("write symbol: %v", err)
	}
	return sid
}

func writeFileByte(path string) error {
	return os.WriteFile(path, []byte("x"), 0o600)
}

func vecBlob(v []float32) []byte {
	buf := make([]byte, len(v)*4)
	for i, x := range v {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(x))
	}
	return buf
}

func searchMode(t *testing.T, engine *search.Engine) string {
	t.Helper()
	_, meta, err := engine.Search(context.Background(), search.Options{Query: "process the payment", Limit: 5})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	return meta.Mode
}

func seedVector(t *testing.T, a *sqlite.Adapter, name string) {
	t.Helper()
	if err := a.WriteEmbedding(context.Background(), seedSymbol(t, a, name), vecBlob([]float32{1, 0, 0})); err != nil {
		t.Fatalf("write embedding: %v", err)
	}
}

// brokenModelCache makes opening the bundled model fail: its library cannot be
// extracted into a cache directory that is a regular file.
func brokenModelCache(t *testing.T) {
	t.Helper()
	badCache := filepath.Join(t.TempDir(), "not-a-dir")
	if err := writeFileByte(badCache); err != nil {
		t.Fatalf("seed bad cache file: %v", err)
	}
	t.Setenv("SENSE_CACHE_DIR", badCache)
}

// With embeddings disabled, vectors in the index are ignored and the model is
// never opened.
func TestDisabledEmbeddingsSearchByKeyword(t *testing.T) {
	t.Setenv("SENSE_EMBEDDINGS", "false")
	brokenModelCache(t)
	a, dir := openEngineTestDB(t)
	seedVector(t, a, "ProcessPayment")

	if mode := searchMode(t, search.BuildEngine(a, dir)); mode != search.ModeKeyword {
		t.Errorf("mode = %q, want keyword", mode)
	}
}

// Without vectors there is nothing to compare a query with, so the model stays
// closed, even when symbols wait for their embedding.
func TestModelStaysClosedWithoutVectors(t *testing.T) {
	t.Setenv("SENSE_EMBEDDINGS", "true")
	brokenModelCache(t)
	a, dir := openEngineTestDB(t)
	seedSymbol(t, a, "PendingThing")

	engine := search.BuildEngine(a, dir)
	if mode := searchMode(t, engine); mode != search.ModeKeyword {
		t.Errorf("mode = %q, want keyword", mode)
	}
	if err := engine.Close(); err != nil {
		t.Errorf("Close without a model: %v", err)
	}
}

func TestSearchReportsVectorsItCannotRead(t *testing.T) {
	t.Setenv("SENSE_EMBEDDINGS", "true")
	a, dir := openEngineTestDB(t)
	engine := search.BuildEngine(a, dir)
	_ = a.Close()

	if _, err := engine.Load(context.Background()); err == nil {
		t.Fatal("expected an error loading vectors from a closed index")
	}
}

// A model that cannot be opened fails the search, not the engine, and the next
// search tries again.
func TestSearchOpensModelAgainAfterFailure(t *testing.T) {
	probe, perr := embed.NewBundledEmbedder(0)
	if perr != nil {
		t.Skipf("bundled embedder unavailable: %v", perr)
	}
	_ = probe.Close()

	t.Setenv("SENSE_EMBEDDINGS", "true")
	t.Setenv("SENSE_CACHE_DIR", t.TempDir())
	goodCache := os.Getenv("SENSE_CACHE_DIR")
	a, dir := openEngineTestDB(t)
	seedVector(t, a, "ProcessPayment")
	engine := search.BuildEngine(a, dir)
	defer func() { _ = engine.Close() }()

	brokenModelCache(t)
	if _, _, err := engine.Search(context.Background(), search.Options{Query: "process the payment"}); err == nil {
		t.Fatal("expected an error when the model cannot be opened")
	}

	t.Setenv("SENSE_CACHE_DIR", goodCache)
	if mode := searchMode(t, engine); mode != search.ModeHybrid {
		t.Errorf("mode = %q, want hybrid", mode)
	}
}

// overlapEmbedder fails the test when two calls run at the same time.
type overlapEmbedder struct {
	paymentQueryEmbedder
	t    *testing.T
	busy atomic.Bool
}

func (e *overlapEmbedder) Embed(ctx context.Context, in []embed.EmbedInput) ([][]float32, error) {
	if !e.busy.CompareAndSwap(false, true) {
		e.t.Error("two searches used the model at once")
	}
	time.Sleep(5 * time.Millisecond)
	defer e.busy.Store(false)
	return e.paymentQueryEmbedder.Embed(ctx, in)
}

func TestSearchesTakeTurnsWithTheModel(t *testing.T) {
	a, _ := openEngineTestDB(t)
	seedFusionIndex(context.Background(), t, a)
	engine := search.NewEngine(a, nil, &overlapEmbedder{t: t})
	engine.ReloadVectors()

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			_, meta, err := engine.Search(context.Background(), search.Options{Query: "payment"})
			if err != nil || meta.Mode != search.ModeHybrid {
				t.Errorf("mode = %q, %v, want a search that uses the model", meta.Mode, err)
			}
		})
		wg.Go(engine.ReloadVectors) // the background embedder, at any time
	}
	wg.Wait()
}

// Vectors written while the engine is in use are found once it is told of them,
// be it the first ones, new ones, or the last one deleted.
func TestReloadedVectorsAreSearched(t *testing.T) {
	ctx := context.Background()
	a, _ := openEngineTestDB(t)
	engine := search.NewEngine(a, nil, &paymentQueryEmbedder{})
	near := func(name string) int64 {
		id := seedSymbol(t, a, name)
		vec := make([]float32, 384)
		vec[0] = 1
		if err := a.WriteEmbedding(ctx, id, vecBlob(vec)); err != nil {
			t.Fatal(err)
		}
		return id
	}
	finds := func(wantMode string, want ...string) {
		t.Helper()
		// No name holds the word, so only the vectors can find them.
		results, meta, err := engine.Search(ctx, search.Options{Query: "invoice"})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range results {
			got = append(got, r.Name)
		}
		slices.Sort(got)
		if meta.Mode != wantMode || !slices.Equal(got, want) {
			t.Errorf("%s search found %v, want %s and %v", meta.Mode, got, wantMode, want)
		}
	}

	finds(search.ModeKeyword)
	first := near("ChargeCard")
	engine.ReloadVectors()
	finds(search.ModeHybrid, "ChargeCard")
	second := near("RefundCard")
	engine.ReloadVectors()
	finds(search.ModeHybrid, "ChargeCard", "RefundCard")
	if err := a.DeleteEmbeddings(ctx, []int64{first, second}); err != nil {
		t.Fatal(err)
	}
	engine.ReloadVectors()
	finds(search.ModeKeyword)
}

// An index that cannot be read for a moment does not leave the engine without
// vectors: the next search reads them again.
func TestVectorsAreReadAgainAfterAFailure(t *testing.T) {
	ctx := context.Background()
	a, _ := openEngineTestDB(t)
	seedFusionIndex(ctx, t, a)
	engine := search.NewEngine(a, nil, &paymentQueryEmbedder{})
	engine.ReloadVectors()

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := engine.Load(cancelled); err == nil {
		t.Fatal("expected an error loading vectors out of time")
	}
	if ok, err := engine.Load(ctx); !ok || err != nil {
		t.Errorf("next load = %v, %v, want the vectors", ok, err)
	}
}

// heldEmbedder keeps a search inside the model until it is released, and notes
// whether it was closed before the search was done.
type heldEmbedder struct {
	paymentQueryEmbedder
	entered, release     chan struct{}
	busy, closed, inside atomic.Bool
}

func (e *heldEmbedder) Embed(ctx context.Context, in []embed.EmbedInput) ([][]float32, error) {
	e.busy.Store(true)
	defer e.busy.Store(false)
	close(e.entered)
	<-e.release
	return e.paymentQueryEmbedder.Embed(ctx, in)
}

func (e *heldEmbedder) Close() error {
	e.inside.Store(e.busy.Load())
	e.closed.Store(true)
	return nil
}

// A server that stops must not free the model under a search.
func TestCloseWaitsForTheRunningSearch(t *testing.T) {
	a, _ := openEngineTestDB(t)
	seedFusionIndex(context.Background(), t, a)
	model := &heldEmbedder{entered: make(chan struct{}), release: make(chan struct{})}
	engine := search.NewEngine(a, nil, model)
	engine.ReloadVectors()

	var wg sync.WaitGroup
	wg.Go(func() {
		if _, _, err := engine.Search(context.Background(), search.Options{Query: "payment"}); err != nil {
			t.Error(err)
		}
	})
	<-model.entered
	wg.Go(func() {
		if err := engine.Close(); err != nil {
			t.Error(err)
		}
	})
	time.Sleep(20 * time.Millisecond) // time for a Close that does not wait
	close(model.release)
	wg.Wait()
	if !model.closed.Load() || model.inside.Load() {
		t.Errorf("closed = %v, during the search = %v, want closed after it", model.closed.Load(), model.inside.Load())
	}
}

// A search can still arrive while the server shuts down. It must not reach the
// released model.
func TestSearchAfterCloseGoesByKeyword(t *testing.T) {
	a, _ := openEngineTestDB(t)
	seedFusionIndex(context.Background(), t, a)
	engine := search.NewEngine(a, nil, &paymentQueryEmbedder{})
	engine.ReloadVectors()
	if mode := searchMode(t, engine); mode != search.ModeHybrid {
		t.Fatalf("mode = %q, want hybrid before Close", mode)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	if mode := searchMode(t, engine); mode != search.ModeKeyword {
		t.Errorf("mode = %q, want keyword after Close", mode)
	}
}

// Whoever borrows the engine's model may close it as any other, and the engine
// goes on with it.
func TestTheEngineLendsItsModel(t *testing.T) {
	a, _ := openEngineTestDB(t)
	engine := search.NewEngine(a, nil, embedtest.NewFakeEmbedder(embed.Dimensions))
	for range 2 {
		model := engine.Embedder()
		vecs, err := model.Embed(context.Background(), []embed.EmbedInput{{Snippet: "x"}})
		if err != nil || len(vecs) != 1 {
			t.Fatalf("%d vectors, %v", len(vecs), err)
		}
		if err := model.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Embedder().Embed(context.Background(), nil); err == nil {
		t.Error("expected an error from an engine without a model")
	}
}

// A model that cannot be opened is an error for the borrower, not a panic, and
// it is tried again the next time.
func TestALentModelThatCannotBeOpenedIsAnError(t *testing.T) {
	t.Setenv("SENSE_EMBEDDINGS", "true")
	brokenModelCache(t)
	a, dir := openEngineTestDB(t)
	engine := search.BuildEngine(a, dir)
	for range 2 {
		if _, err := engine.Embedder().Embed(context.Background(), []embed.EmbedInput{{Snippet: "x"}}); err == nil || !strings.Contains(err.Error(), "open embedding model") {
			t.Errorf("err = %v, want that the model does not open", err)
		}
	}
}
