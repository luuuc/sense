package scan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/luuuc/sense/internal/ignore"
	"github.com/luuuc/sense/internal/sqlite"
	"github.com/luuuc/sense/internal/summary"
)

// IncrementalOptions controls an incremental re-index.
type IncrementalOptions struct {
	Root          string
	Idx           *sqlite.Adapter
	Matcher       *ignore.Matcher
	MaxFileSizeKB int
	Output        io.Writer
	Warnings      io.Writer
	Changed       []string     // relative paths of modified/created files
	Removed       []string     // relative paths of deleted files
	Parsers       *ParserCache // reusable parser cache; nil creates a temporary one
}

// RunIncremental re-indexes a specific set of changed files and removes
// deleted ones. It uses the same per-file processing and edge resolution as the
// full scan but scoped to the provided paths. It drops the embeddings the
// change outdates and leaves writing new ones to EmbedPending. summary.md is
// only marked as outdated: session start, its one reader, builds it.
func RunIncremental(ctx context.Context, opts IncrementalOptions) (*Result, error) {
	out := opts.Output
	if out == nil {
		out = io.Discard
	}
	warn := opts.Warnings
	if warn == nil {
		warn = os.Stderr
	}

	parsers := opts.Parsers
	ownParsers := parsers == nil
	if ownParsers {
		parsers = NewParserCache()
	}

	h := &harness{
		ctx:       ctx,
		idx:       opts.Idx,
		startedAt: time.Now(),
		out:       out,
		warn:      warn,
		// root anchors the go.mod module-table walk; without it the Go path
		// lane would be inert on incremental rescans and healed bands would
		// regress on the first touched caller file (the load-bearing
		// incremental leg).
		root:          opts.Root,
		progress:      newProgress(out, true),
		collector:     newWarningCollector(),
		parsers:       parsers.parsers,
		matcher:       opts.Matcher,
		maxFileSizeKB: opts.MaxFileSizeKB,
		seenPaths:     map[string]bool{},
	}
	if ownParsers {
		defer parsers.Close()
	}

	start := time.Now()
	var phases PhaseTiming

	symStmt, err := opts.Idx.PrepareSymbolStmt(ctx)
	if err != nil {
		return nil, fmt.Errorf("prepare symbol stmt: %w", err)
	}
	defer func() { _ = symStmt.Close() }()
	h.symbolStmt = symStmt
	defer func() { h.symbolStmt = nil }()

	t0 := time.Now()
	if err := h.processFiles(opts.Root, opts.Changed, opts.Removed); err != nil {
		return nil, err
	}
	h.restampUnchanged()
	phases.Walk = time.Since(t0) - h.beginTime
	phases.RemoveStale = h.beginTime

	if err := h.writeLinks(false, &phases); err != nil {
		return nil, err
	}

	if h.changed > 0 || h.removed > 0 {
		err := errors.Join(summary.MarkOutdated(ctx, opts.Idx), summary.StoreDescription(ctx, opts.Idx, opts.Root))
		if err != nil {
			_, _ = fmt.Fprintf(warn, "warn: mark summary outdated: %v\n", err)
		}
	}

	return buildIncrementalResult(h, opts, time.Since(start), phases), nil
}

// buildIncrementalResult assembles the incremental run summary from the harness
// tallies. Files counts only the changed set an incremental scan was handed.
func buildIncrementalResult(h *harness, opts IncrementalOptions, elapsed time.Duration, phases PhaseTiming) *Result {
	return &Result{
		Files:      len(opts.Changed),
		Indexed:    h.indexed,
		Changed:    h.changed,
		Skipped:    h.skipped,
		Removed:    h.removed,
		Symbols:    h.symbols,
		Edges:      h.edges,
		Unresolved: h.unresolved,
		External:   h.droppedExternal,
		Warnings:   h.collector.count(),
		Duration:   elapsed,
		Phases:     phases,
	}
}
