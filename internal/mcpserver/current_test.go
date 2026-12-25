package mcpserver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/luuuc/sense/internal/flock"
	"github.com/luuuc/sense/internal/freshen"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/scan/scantest"
	"github.com/luuuc/sense/internal/sqlite"
)

// liveProject is a scanned project that sessions ask about while it changes.
type liveProject struct {
	*scantest.Repo
	t *testing.T
}

func newLiveProject(t *testing.T) *liveProject {
	t.Helper()
	hermeticEnv(t)
	repo := scantest.NewRepo(t, map[string]string{
		".sense/config.yml": "ignore: []\n",
		"base.rb":           "class Base\n  def go\n  end\nend\n",
		"user.rb":           "class User\n  def run\n    Base.new.go\n  end\nend\n",
	})
	_, a := repo.Scan(scan.Options{})
	_ = a.Close()
	return &liveProject{repo, t}
}

// session starts an MCP server on the project. The returned handlers let a test
// shorten how long the server waits.
func (p *liveProject) session() (*client.Client, *handlers, func()) {
	p.t.Helper()
	s, h, cleanup, err := buildMCPServer(RunOptions{Dir: p.Root})
	if err != nil {
		p.t.Fatal(err)
	}
	stop := sync.OnceFunc(cleanup)
	p.t.Cleanup(stop)
	return connect(p.t, s), h, stop
}

func (p *liveProject) index() *sqlite.Adapter {
	p.t.Helper()
	a, err := sqlite.Open(context.Background(), filepath.Join(p.Root, ".sense", "index.db"))
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = a.Close() })
	return a
}

// settle waits until the dates of the files are old enough to be trusted, so
// that the next check reads none again.
func (p *liveProject) settle(c *client.Client) {
	p.t.Helper()
	time.Sleep(2100 * time.Millisecond)
	wantAnswer(p.t, call(p.t, c, "sense_graph", map[string]any{"symbol": "Base"}), "Base")
}

// note returns the line that says the index may be behind, "" without one.
func note(res *mcp.CallToolResult) string {
	for _, c := range res.Content[1:] {
		if text, ok := c.(mcp.TextContent); ok {
			return text.Text
		}
	}
	return ""
}

func wantAnswer(t *testing.T, res *mcp.CallToolResult, want string) {
	t.Helper()
	if text := resultText(t, res); !strings.Contains(text, want) {
		t.Errorf("answer lacks %q: %s", want, text)
	}
	if n := note(res); n != "" {
		t.Errorf("unexpected note: %s", n)
	}
}

func TestEveryToolSeesAnEditAtOnce(t *testing.T) {
	p := newLiveProject(t)
	c, _, _ := p.session()
	for i, tc := range []struct {
		tool string
		args func(name string) map[string]any
		want func(name string) string
	}{
		{"sense_graph", func(n string) map[string]any { return map[string]any{"symbol": n} }, func(n string) string { return n }},
		{"sense_blast", func(n string) map[string]any { return map[string]any{"symbol": n} }, func(n string) string { return n }},
		{"sense_search", func(n string) map[string]any { return map[string]any{"query": n} }, func(n string) string { return n }},
		{"sense_status", func(string) map[string]any { return nil }, func(string) string { return `"files":7` }},
		{"sense_conventions", func(string) map[string]any { return map[string]any{"min_strength": 0.1} }, func(string) string { return "Many" }},
	} {
		name := "Fresh" + string(rune('A'+i))
		file := strings.ToLower(name) + ".rb"
		p.Write(file, "class "+name+"\nend\n")
		if tc.tool == "sense_conventions" {
			// A base class that everything inherits from is a key symbol.
			p.Write(file, "class Many\nend\nclass M1 < Many\nend\nclass M2 < Many\nend\nclass M3 < Many\nend\n")
			p.Write("more.rb", "class M4 < Many\nend\nclass M5 < Many\nend\n")
		}
		if tc.tool == "sense_status" {
			p.Write("extra.rb", "class Extra\nend\n")
		}
		wantAnswer(t, call(t, c, tc.tool, tc.args(name)), tc.want(name))
	}
}

func TestADeletedFileIsGoneAtOnce(t *testing.T) {
	p := newLiveProject(t)
	c, _, _ := p.session()
	wantAnswer(t, call(t, c, "sense_graph", map[string]any{"symbol": "Base#go"}), "User#run")
	if err := os.Remove(filepath.Join(p.Root, "user.rb")); err != nil {
		t.Fatal(err)
	}
	if text := resultText(t, call(t, c, "sense_graph", map[string]any{"symbol": "Base#go"})); strings.Contains(text, "User#run") {
		t.Errorf("a caller in a deleted file is still there: %s", text)
	}
}

func TestTwoSessionsAskedTogetherBothSeeTheEdit(t *testing.T) {
	p := newLiveProject(t)
	one, _, stopOne := p.session()
	two, _, _ := p.session()
	for i := range 10 {
		name := "Both" + string(rune('A'+i))
		p.Write("both.rb", "class "+name+"\nend\n")
		var wg sync.WaitGroup
		for _, c := range []*client.Client{one, two, one, two} {
			wg.Go(func() { wantAnswer(t, call(t, c, "sense_graph", map[string]any{"symbol": name}), name) })
		}
		wg.Wait()
	}

	stopOne()
	p.Write("after.rb", "class AfterTheFirst\nend\n")
	wantAnswer(t, call(t, two, "sense_graph", map[string]any{"symbol": "AfterTheFirst"}), "AfterTheFirst")
}

// The answer comes from the index as it is, and says so. The queries after it
// do not wait as long again, and the update still lands.
func TestAQueryStopsWaitingAtItsLimit(t *testing.T) {
	p := newLiveProject(t)
	c, h, _ := p.session()
	p.settle(c)
	h.current.limit = time.Second

	release, err := flock.Exclusive(context.Background(), scan.UpdateLock(filepath.Join(p.Root, ".sense")))
	if err != nil {
		t.Fatal(err)
	}
	p.Write("late.rb", "class Late\nend\n")
	start := time.Now()
	res := call(t, c, "sense_graph", map[string]any{"symbol": "Base"})
	if waited := time.Since(start); waited < time.Second || waited > 3*time.Second {
		t.Errorf("waited %v, want about 1s", waited)
	}
	if text := resultText(t, res); !strings.Contains(text, "Base") || !strings.Contains(text, `"stale_files_seen":1`) {
		t.Errorf("answer = %s, want Base from the old index, one file behind", text)
	}
	if n := note(res); !strings.Contains(n, "up to 1 file(s) behind") {
		t.Errorf("note = %q, want how far behind", n)
	}
	start = time.Now()
	if n := note(call(t, c, "sense_graph", map[string]any{"symbol": "Base"})); n == "" {
		t.Error("the next answer lacks the note")
	}
	if waited := time.Since(start); waited > 900*time.Millisecond {
		t.Errorf("the next query waited %v", waited)
	}

	release()
	h.current.limit = 10 * time.Second
	h.current.gaveUp = time.Time{}
	wantAnswer(t, call(t, c, "sense_graph", map[string]any{"symbol": "Late"}), "Late")
}

// With nothing to update, only the lock tells that another process is halfway
// through a change.
// Short waits that fail must not put off the next full one, and once the slow
// update is over every query waits for the right answer again.
func TestSteadyQuestionsGetAFullWaitAgain(t *testing.T) {
	limit := 400 * time.Millisecond
	c := &current{senseDir: t.TempDir(), limit: limit}
	c.ctx, c.stop = context.WithCancel(context.Background())
	t.Cleanup(func() { c.stop(); c.wg.Wait() })
	slow := make(chan struct{})
	c.check = func(ctx context.Context) (bool, error) {
		select {
		case <-slow:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	start, full := time.Now(), 0
	for time.Since(start) < 4*limit {
		asked := time.Now()
		if _, err := c.catchUp(context.Background(), false); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want a timeout", err)
		}
		if time.Since(asked) >= limit {
			full++
		}
	}
	if full < 2 {
		t.Errorf("%d queries waited the whole limit, want one now and then", full)
	}
	close(slow)
	if release, err := c.catchUp(context.Background(), false); err != nil {
		t.Fatal(err)
	} else {
		release()
	}
	if got := c.patience(); got != limit {
		t.Errorf("a query waits %v after the slow update, want %v", got, limit)
	}
}

func TestAQueryDoesNotReadAHalfDoneUpdateUnlabelled(t *testing.T) {
	p := newLiveProject(t)
	c, h, _ := p.session()
	p.settle(c)
	h.current.limit = 300 * time.Millisecond
	release, err := flock.Exclusive(context.Background(), scan.UpdateLock(filepath.Join(p.Root, ".sense")))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if n := note(call(t, c, "sense_graph", map[string]any{"symbol": "Base"})); !strings.Contains(n, "still being updated") {
		t.Errorf("note = %q", n)
	}
}

func TestQueriesWhileAnotherWriterIsBusy(t *testing.T) {
	p := newLiveProject(t)
	c, h, _ := p.session()
	other := p.index()
	begin := func() {
		t.Helper()
		if _, err := other.DB().Exec("BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
	}
	end := func() {
		if _, err := other.DB().Exec("ROLLBACK"); err != nil {
			t.Error(err)
		}
	}
	p.settle(c)

	begin()
	start := time.Now()
	wantAnswer(t, call(t, c, "sense_graph", map[string]any{"symbol": "Base"}), "Base")
	if waited := time.Since(start); waited > time.Second {
		t.Errorf("with nothing changed the query waited %v for the writer", waited)
	}

	p.Write("busy.rb", "class Busy\nend\n")
	time.AfterFunc(500*time.Millisecond, end)
	wantAnswer(t, call(t, c, "sense_graph", map[string]any{"symbol": "Busy"}), "Busy")

	begin()
	defer end()
	h.current.limit = 300 * time.Millisecond
	p.Write("busier.rb", "class Busier\nend\n")
	if res := call(t, c, "sense_graph", map[string]any{"symbol": "Base"}); note(res) == "" || res.IsError {
		t.Errorf("want the old answer with a note, got %s", resultText(t, res))
	}
}

func TestACheckThatFailsIsReported(t *testing.T) {
	p := newLiveProject(t)
	c, _, _ := p.session()
	p.Write(".sense/config.yml", "ignore: [\n")
	res := call(t, c, "sense_graph", map[string]any{"symbol": "Base"})
	if n := note(res); !strings.Contains(resultText(t, res), "Base") || !strings.Contains(n, "could not check") || !strings.Contains(n, "config") {
		t.Errorf("note = %q, want the reason", n)
	}

	p.Write(".sense/config.yml", "ignore: []\n")
	if _, err := p.index().DB().Exec("PRAGMA user_version = 0"); err != nil {
		t.Fatal(err)
	}
	if n := note(call(t, c, "sense_graph", map[string]any{"symbol": "Base"})); !strings.Contains(n, "no `sense scan` has finished") {
		t.Errorf("note = %q, want that a scan is rebuilding the index", n)
	}
}

func TestACheckTurnedAwayByAWriterIsTriedAgain(t *testing.T) {
	p := newLiveProject(t)
	c, h, _ := p.session()
	other := p.index()
	if _, err := other.DB().Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	impatient := sqlite.OpenImpatient(filepath.Join(p.Root, ".sense", "index.db"))
	_, busy := impatient.Exec("BEGIN IMMEDIATE")
	_, _ = other.DB().Exec("ROLLBACK")
	_ = impatient.Close()
	if !sqlite.IsBusy(busy) {
		t.Fatalf("err = %v, want busy", busy)
	}
	calls := 0
	h.current.check = func(ctx context.Context) (bool, error) {
		if calls++; calls == 1 {
			return false, busy
		}
		return h.current.checker.Check(ctx)
	}
	p.Write("retry.rb", "class Retry\nend\n")
	wantAnswer(t, call(t, c, "sense_graph", map[string]any{"symbol": "Retry"}), "Retry")
	if calls != 2 {
		t.Errorf("%d checks, want 2", calls)
	}
}

func TestServerNeedsTheConnectionsItWritesThrough(t *testing.T) {
	p := newLiveProject(t)
	t.Setenv("SENSE_EMBEDDINGS", "true")
	for fail := 2; fail <= 3; fail++ {
		d, opened := defaultDeps(), 0
		d.openIndex = func(ctx context.Context, dir string) (*sqlite.Adapter, error) {
			if opened++; opened == fail {
				return nil, errors.New("no more connections")
			}
			return defaultDeps().openIndex(ctx, dir)
		}
		if _, _, err := buildHandlers(RunOptions{Dir: p.Root}, d); err == nil || !strings.Contains(err.Error(), "no more connections") {
			t.Errorf("open number %d fails: err = %v", fail, err)
		}
	}
}

// A folder nobody can write in, or whose lock cannot be taken, still gets
// answers.
func TestAServerThatCannotMarkItsSessionStillAnswers(t *testing.T) {
	p := newLiveProject(t)
	if err := os.Mkdir(filepath.Join(p.Root, ".sense", "session.lock"), 0o755); err != nil {
		t.Fatal(err)
	}
	c, _, stop := p.session()
	p.Write("new.rb", "class Fresh\nend\n")
	wantAnswer(t, call(t, c, "sense_graph", map[string]any{"symbol": "Fresh"}), "Fresh")
	stop()
}

// No update may start under a query, or the query reads half of it and says
// nothing.
func TestNoUpdateStartsWhileAToolAnswers(t *testing.T) {
	p := newLiveProject(t)
	_, h, _ := p.session()
	once, cancel := context.WithCancel(context.Background())
	cancel()
	locked := func() bool {
		release, err := flock.Exclusive(once, scan.UpdateLock(filepath.Join(p.Root, ".sense")))
		if err != nil {
			return true
		}
		release()
		return false
	}
	res, err := h.answer(context.Background(), toolReq(nil), func(*handlers, context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if !locked() {
			t.Error("an update could start while the tool answers")
		}
		return mcp.NewToolResultText("done"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, res, "done")
	if locked() {
		t.Error("the answered query still keeps updates away")
	}
}

// `sense setup --undo` deletes the index unless a session uses it.
func TestAServerHoldsTheIndexUntilItStops(t *testing.T) {
	p := newLiveProject(t)
	_, _, stop := p.session()
	if !freshen.InSession(p.Root) {
		t.Error("the index looks unused while a server runs")
	}
	stop()
	if freshen.InSession(p.Root) {
		t.Error("the index looks used after the server stopped")
	}
}
