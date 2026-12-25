package mcpserver

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/embed"
	"github.com/luuuc/sense/internal/embed/embedtest"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/search"
	"github.com/luuuc/sense/internal/sqlite"
)

// searchingSession is the part of a session that searches by meaning, with a
// fake model.
type searchingSession struct {
	*vectors
	t      *testing.T
	engine *search.Engine
	debt   func() int
}

func newSearchingSession(t *testing.T, p *liveProject) *searchingSession {
	t.Helper()
	index := p.index()
	engine := search.NewEngine(index, nil, embedtest.NewFakeEmbedder(embed.Dimensions))
	d := defaultDeps()
	d.embedPending = func(ctx context.Context, a *sqlite.Adapter, dir string) (int, error) {
		return scan.EmbedPendingWith(ctx, a, dir, embedtest.NewFakeEmbedder(embed.Dimensions))
	}
	v, err := newVectors(context.Background(), p.Root, engine, d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.index.Close() })
	return &searchingSession{v, t, engine, func() int {
		n, err := index.EmbeddingDebtCount(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return n
	}}
}

func (s *searchingSession) mode() string {
	s.t.Helper()
	s.prepareSearch(context.Background())
	_, meta, err := s.engine.Search(context.Background(), search.Options{Query: "run the base"})
	if err != nil {
		s.t.Fatal(err)
	}
	return meta.Mode
}

func TestASearchEmbedsAFewPendingSymbolsFirst(t *testing.T) {
	p := newLiveProject(t)
	s := newSearchingSession(t, p)
	if got := s.mode(); got != search.ModeKeyword || s.debt() == 0 {
		t.Fatalf("mode = %q with %d pending, want keyword: nothing said that symbols are pending", got, s.debt())
	}
	s.ask()
	if got := s.mode(); got != search.ModeHybrid || s.debt() != 0 {
		t.Errorf("mode = %q with %d pending, want hybrid with none", got, s.debt())
	}
}

func TestASearchReadsWhatAnotherSessionEmbedded(t *testing.T) {
	p := newLiveProject(t)
	one, two := newSearchingSession(t, p), newSearchingSession(t, p)
	if got := two.mode(); got != search.ModeKeyword {
		t.Fatalf("mode = %q, want keyword", got)
	}
	one.ask()
	one.mode()
	if got := two.mode(); got != search.ModeHybrid {
		t.Errorf("mode = %q, want hybrid", got)
	}
}

func TestTheBackgroundEmbedsWhatIsPending(t *testing.T) {
	p := newLiveProject(t)
	s := newSearchingSession(t, p)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.embedWhenAsked(ctx) }()
	s.ask()
	s.ask() // asked twice is asked once
	for deadline := time.Now().Add(10 * time.Second); s.debt() > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("still pending after 10s")
		}
	}
	stop()
	<-done
}

// Search goes on without the vectors it could not get, and asks again next time.
func TestASearchDoesWithoutVectorsItCannotWrite(t *testing.T) {
	p := newLiveProject(t)
	s := newSearchingSession(t, p)
	works := s.d.embedBeforeSearch
	s.d.embedBeforeSearch = func(context.Context, *sqlite.Adapter, string, embed.Embedder) (bool, error) {
		return false, errors.New("no model")
	}
	s.d.embedPending = func(context.Context, *sqlite.Adapter, string) (int, error) { return 0, errors.New("no model") }
	s.ask()
	if got := s.mode(); got != search.ModeKeyword {
		t.Errorf("mode = %q, want keyword", got)
	}
	ctx, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	s.embedWhenAsked(ctx) // must outlive the failure
	s.d.embedBeforeSearch = works
	if got := s.mode(); got != search.ModeHybrid {
		t.Errorf("mode = %q, want hybrid once the model works", got)
	}
}

// Through the server: a search finds by meaning what was written just before
// it. The background embeds nothing here, so only the search can have done it.
func TestASearchFindsByMeaningWhatWasJustWritten(t *testing.T) {
	p := newLiveProject(t)
	t.Setenv("SENSE_EMBEDDINGS", "true")
	d := defaultDeps()
	d.embedPending = func(context.Context, *sqlite.Adapter, string) (int, error) { return 0, nil }
	s, h, cleanup, err := buildMCPServerWithDeps(RunOptions{Dir: p.Root}, d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	h.search = search.NewEngine(h.adapter, nil, embedtest.NewFakeEmbedder(embed.Dimensions))
	h.current.vectors.engine = h.search
	c := connect(t, s)
	for _, name := range []string{"base", "fresh", "fresher"} { // the first search does what the scan left
		p.Write(name+".rb", "class "+strings.ToUpper(name)+"\n  def go\n  end\nend\n")
		wantAnswer(t, call(t, c, "sense_search", map[string]any{"query": "run the base"}), `"search_mode":"hybrid`)
		if debt, err := h.adapter.EmbeddingDebtCount(context.Background()); debt != 0 || err != nil {
			t.Errorf("after %s.rb: %d symbols the search could not find by meaning, %v", name, debt, err)
		}
	}
}
