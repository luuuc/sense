package freshen

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/luuuc/sense/internal/config"
	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/flock"
	"github.com/luuuc/sense/internal/ignore"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/sqlite"
	"github.com/luuuc/sense/internal/tree"
)

// ErrIndexIncomplete says that no scan has finished on this index, so there is
// nothing to bring up to date.
var ErrIndexIncomplete = errors.New("freshen: the index is not complete")

// Checker brings an index up to date with its working tree when asked to. It
// compares the tree with the state saved in the index after the last update,
// and indexes the difference. Any number of processes may check one index.
type Checker struct {
	root string
	idx  *sqlite.Adapter

	// MaxFiles, when above 0, has Check leave larger changes alone, with a
	// scan.TooManyFilesError. It is for a caller with little time: an update that
	// is cut short makes the next one several times longer.
	MaxFiles int

	mu    sync.Mutex // one check at a time
	state *tree.State
	// version is that of state in the index, 0 before the first one.
	version       int64
	started       bool
	matcher       *ignore.Matcher
	maxFileSizeKB int

	behind atomic.Int64 // see Behind
}

// NewChecker returns a Checker for the index of the project at root. It writes
// through idx, which the caller closes.
func NewChecker(root string, idx *sqlite.Adapter) *Checker {
	c := &Checker{root: root, idx: idx}
	c.behind.Store(-1)
	return c
}

// Behind returns how many files the index may be behind the tree: the ones the
// last check found to read, or 0 once it is done with them. It returns -1 when
// unknown, and does not wait for a check.
func (c *Checker) Behind() int { return int(c.behind.Load()) }

// Check updates the index if the tree changed since the last update, and
// reports whether the index may have changed since the last check, by any process.
// An update by another one counts even if it only read a file again.
//
// The tree state is saved last, so an update that is cut short is done again by
// the next check.
func (c *Checker) Check(ctx context.Context) (changed bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer func() {
		if err == nil {
			c.behind.Store(0)
		}
	}()
	if !c.idx.ScanComplete(ctx) {
		c.behind.Store(-1)
		return false, cmp.Or(ctx.Err(), ErrIndexIncomplete)
	}
	last := c.version
	if err := c.load(ctx); err != nil {
		return false, err
	}
	overtaken := last != 0 && c.version != last
	owed := false
	if !c.started {
		if owed, err = c.idx.HasUnfinishedFiles(ctx); err != nil {
			return false, err
		}
	}
	diff, err := c.compare()
	if err != nil {
		return false, err
	}
	if diff == nil && !owed {
		c.started = true
		return overtaken, nil
	}

	release, err := flock.Exclusive(ctx, scan.UpdateLock(filepath.Join(c.root, ".sense")))
	if err != nil {
		return false, err
	}
	defer release()
	before := c.version
	if err := c.load(ctx); err != nil {
		return false, err
	}
	if c.version != before {
		overtaken = true
		// Another process did an update while this one waited.
		if diff, err = c.compare(); err != nil || diff == nil {
			return true, err
		}
	}
	changed, err = c.update(ctx, diff)
	c.started = c.started || err == nil
	return changed || overtaken, err
}

// load reads the saved state, unless this process holds that version already.
func (c *Checker) load(ctx context.Context) error {
	version, err := c.idx.TreeStateVersion(ctx)
	if err != nil || version == c.version && version != 0 {
		return err
	}
	saved, version, err := c.idx.TreeState(ctx)
	if err != nil {
		return err
	}
	c.version = version
	c.matcher = nil // another process may have read new rules since
	if c.state, err = tree.Decode(saved); err != nil {
		c.state = nil // none, or damaged: look at every file
	}
	return nil
}

func (c *Checker) compare() (*tree.Diff, error) {
	cfg, err := config.Load(c.root)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	diff, err := tree.Check(c.root, c.state, tree.Options{
		Key:     treeKey(cfg.Scan.MaxFileSizeKB),
		Source:  func(rel string) bool { return extract.ForExtension(filepath.Ext(rel)) != nil },
		Matcher: c.loadMatcher,
	})
	if err != nil {
		return nil, fmt.Errorf("check the tree: %w", err)
	}
	if diff != nil {
		c.behind.Store(int64(len(diff.Changed) + len(diff.Removed)))
		if diff.Full {
			c.behind.Store(-1) // every file looks new
		}
	}
	return diff, nil
}

// treeKey names what decides which files are indexed, besides the ignore files.
// A binary that knows one more language, or a new size limit, looks at every
// file again.
func treeKey(maxFileSizeKB int) string {
	return strings.Join(slices.Concat([]string{"1", strconv.Itoa(maxFileSizeKB)}, extract.Extensions(), ignore.DefaultPatterns()), " ")
}

func (c *Checker) loadMatcher(changed bool) (tree.Matcher, error) {
	if c.matcher == nil || changed {
		if err := c.readRules(); err != nil {
			return nil, err
		}
	}
	return c.matcher, nil
}

func (c *Checker) readRules() error {
	cfg, err := config.Load(c.root)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	m, err := ignore.Build(c.root, cfg.Ignore)
	if err != nil {
		return fmt.Errorf("build ignore matcher: %w", err)
	}
	c.matcher, c.maxFileSizeKB = m, cfg.Scan.MaxFileSizeKB
	return nil
}

// update indexes the difference and saves the state. A nil diff only finishes
// what an interrupted update left.
func (c *Checker) update(ctx context.Context, diff *tree.Diff) (changed bool, err error) {
	if diff == nil {
		diff = &tree.Diff{State: c.state}
	}
	if diff.Full {
		if diff.Removed, err = c.indexedOutside(ctx, diff.State); err != nil {
			return false, err
		}
	}
	if c.matcher == nil {
		if err := c.readRules(); err != nil {
			return false, err
		}
	}
	res, err := scan.RunIncremental(ctx, scan.IncrementalOptions{
		Root:          c.root,
		Idx:           c.idx,
		Matcher:       c.matcher,
		MaxFileSizeKB: c.maxFileSizeKB,
		Output:        io.Discard,
		Warnings:      io.Discard,
		Changed:       diff.Changed,
		Removed:       diff.Removed,
		MaxFiles:      c.MaxFiles,
	})
	if many := (*scan.TooManyFilesError)(nil); errors.As(err, &many) {
		c.behind.Store(int64(many.Files))
	}
	if err != nil {
		return false, fmt.Errorf("update the index: %w", err)
	}
	diff.State.Doubt(res.Failed)
	version, err := c.idx.SaveTreeState(ctx, diff.State.Encode())
	if err != nil {
		return false, err
	}
	c.state, c.version = diff.State, version
	return res.Changed+res.Removed > 0, nil
}

// indexedOutside lists the indexed files that the tree no longer has.
func (c *Checker) indexedOutside(ctx context.Context, state *tree.State) ([]string, error) {
	indexed, err := c.idx.FilePaths(ctx)
	if err != nil {
		return nil, err
	}
	present := make(map[string]bool, len(indexed))
	for _, rel := range state.Files() {
		present[rel] = true
	}
	return slices.DeleteFunc(indexed, func(rel string) bool { return present[rel] }), nil
}
