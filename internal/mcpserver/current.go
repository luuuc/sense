package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/luuuc/sense/internal/cli"
	"github.com/luuuc/sense/internal/flock"
	"github.com/luuuc/sense/internal/freshen"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/search"
	"github.com/luuuc/sense/internal/sqlite"
)

// graceLimit is how long a query waits when another one just gave up, as during
// a long scan.
const graceLimit = 250 * time.Millisecond

// current keeps the index in step with the working tree. Nothing runs between
// queries, except the embeddings that the last update left to write.
type current struct {
	senseDir string
	index    *sqlite.Adapter // the updates write through it
	checker  *freshen.Checker
	check    func(context.Context) (changed bool, err error)
	limit    time.Duration

	ctx  context.Context // ends with the server
	stop context.CancelFunc
	wg   sync.WaitGroup
	end  func() // of the session

	mu       sync.Mutex
	next     *round // the check that has not started yet, if a query waits for one
	checking bool
	gaveUp   time.Time // when a query last waited the whole limit for nothing, zero once a check ends well

	vectors *vectors // nil with embeddings off
}

// round is one check, shared by the queries that came before it started.
type round struct {
	done chan struct{}
	err  error
}

func newCurrent(ctx context.Context, dir string, engine *search.Engine, d deps) (*current, error) {
	index, err := d.openIndex(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("sense mcp: %w", err)
	}
	c := &current{senseDir: filepath.Join(dir, ".sense"), index: index, checker: freshen.NewChecker(dir, index), limit: freshen.AnswerLimit}
	c.check = c.checker.Check
	c.ctx, c.stop = context.WithCancel(ctx)
	if c.end, err = freshen.HoldSession(dir); err != nil {
		c.end = func() {} // a read-only folder, which nobody can delete either
	}
	if cli.EmbeddingsEnabled(dir) {
		if c.vectors, err = newVectors(ctx, dir, engine, d); err != nil {
			c.close()
			return nil, err
		}
		c.wg.Go(func() { c.vectors.embedWhenAsked(c.ctx) })
		c.vectors.ask()
	}
	return c, nil
}

// close cuts short what is running. The next check, by any process, finishes it.
func (c *current) close() {
	c.stop()
	c.wg.Wait()
	_ = c.index.Close()
	if c.vectors != nil {
		_ = c.vectors.index.Close()
	}
	c.end()
}

// answer runs a tool on an up-to-date index, or adds to its result why the
// index may not be.
func (h *handlers) answer(ctx context.Context, req mcp.CallToolRequest, handle func(*handlers, context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)) (*mcp.CallToolResult, error) {
	if h.current == nil {
		return handle(h, ctx, req)
	}
	release, err := h.current.catchUp(ctx, req.Params.Name == "sense_search")
	defer release()
	res, herr := handle(h, ctx, req)
	if err != nil && res != nil {
		res.Content = append(res.Content, mcp.NewTextContent(freshen.BehindNote(err, h.current.checker.Behind(), "Ask again in a moment, or read the files that changed.")))
	}
	return res, herr
}

// catchUp waits until the index matches the tree as it was when catchUp was
// called, and keeps updates away until release. An error says why the index may
// be behind; release must be called all the same.
func (c *current) catchUp(ctx context.Context, forSearch bool) (release func(), err error) {
	patience := c.patience()
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	defer func() {
		// A short wait that fails does not count, or steady questions would
		// never get a full one again.
		if patience == c.limit && errors.Is(err, context.DeadlineExceeded) {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.gaveUp = time.Now()
		}
	}()
	if err := c.waitForCheck(ctx); err != nil {
		return func() {}, err
	}
	if forSearch && c.vectors != nil {
		c.vectors.prepareSearch(ctx)
	}
	release, err = flock.Shared(ctx, scan.UpdateLock(c.senseDir))
	if err != nil {
		return func() {}, err
	}
	return release, nil
}

func (c *current) patience() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.gaveUp) < c.limit {
		return min(graceLimit, c.limit)
	}
	return c.limit
}

// waitForCheck waits for a check that starts from now on. One that another
// writer turned away is tried again while there is time.
func (c *current) waitForCheck(ctx context.Context) error {
	for {
		r := c.join()
		select {
		case <-r.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		if !sqlite.IsBusy(r.err) || ctx.Err() != nil {
			return r.err
		}
	}
}

// join returns the next check to start. It goes on when the queries stop
// waiting, so an update that takes longer than they do still ends.
func (c *current) join() *round {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.next == nil {
		c.next = &round{done: make(chan struct{})}
	}
	if !c.checking {
		c.checking = true
		c.wg.Go(c.runChecks)
	}
	return c.next
}

func (c *current) runChecks() {
	for {
		c.mu.Lock()
		r := c.next
		c.next = nil
		c.checking = r != nil
		c.mu.Unlock()
		if r == nil {
			return
		}
		var changed bool
		if changed, r.err = c.check(c.ctx); r.err != nil {
			fmt.Fprintf(os.Stderr, "sense mcp: index check failed: %v\n", r.err)
		}
		if changed && c.vectors != nil {
			c.vectors.ask()
		}
		if r.err == nil { // the slow update is over
			c.mu.Lock()
			c.gaveUp = time.Time{}
			c.mu.Unlock()
		}
		close(r.done)
	}
}

// staleFiles is how many files the index may be behind, nil when unknown.
func (h *handlers) staleFiles() *int {
	n := 0
	if h.current != nil {
		n = h.current.checker.Behind()
	}
	if n < 0 {
		return nil
	}
	return &n
}
