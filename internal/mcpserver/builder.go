// Package mcpserver implements the `sense mcp` stdio server that
// exposes graph, blast, and status tools over the Model Context
// Protocol. Built on github.com/mark3labs/mcp-go — the de-facto Go
// MCP SDK. Each handler is a thin wrapper around the same engine code
// the CLI commands call, marshalled through internal/mcpio.
package mcpserver

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/luuuc/sense/internal/cli"
	"github.com/luuuc/sense/internal/embed"
	"github.com/luuuc/sense/internal/mcpio"
	"github.com/luuuc/sense/internal/metrics"
	"github.com/luuuc/sense/internal/profile"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/search"
	"github.com/luuuc/sense/internal/sqlite"
	"github.com/luuuc/sense/internal/version"
)

const serverInstructions = mcpio.ServerInstructions

// RunOptions configures the MCP server.
type RunOptions struct {
	Dir string

	// diag receives the bootstrap diagnostics (schema-rebuild and
	// embedding-model-mismatch warnings). It is an internal construction seam,
	// not part of the public API: it defaults to os.Stderr, and tests in this
	// package set it to capture and assert the warning text. Keeping it a
	// per-call field (never a package global) means concurrent servers cannot
	// stomp each other's output.
	diag io.Writer
}

// resolveDiag returns the writer for bootstrap diagnostics, defaulting to
// os.Stderr so production output is unchanged when no writer is injected.
func resolveDiag(opts RunOptions) io.Writer {
	if opts.diag != nil {
		return opts.diag
	}
	return os.Stderr
}

// deps are buildMCPServer's process-edge collaborators, injected so the
// orchestration error paths — a working-directory fault, a self-healing
// rebuild whose scan or reopen fails, a one-shot embed that finds no work or
// cannot reload its vectors — are reachable in a test without a live ONNX
// runtime or a forced on-disk corruption. Production wires the real functions
// via defaultDeps; the public Run / RunWithOptions signatures carry no seam.
type deps struct {
	getwd             func() (string, error)
	openIndex         func(context.Context, string) (*sqlite.Adapter, error)
	scanRun           func(context.Context, scan.Options) (*scan.Result, error)
	embedPending      func(context.Context, *sqlite.Adapter, string) (int, error)
	embedBeforeSearch func(context.Context, *sqlite.Adapter, string, embed.Embedder) (bool, error)
}

// defaultDeps wires the builder's collaborators to the real implementations.
func defaultDeps() deps {
	return deps{
		getwd:             os.Getwd,
		openIndex:         cli.OpenIndex,
		scanRun:           scan.Run,
		embedPending:      scan.EmbedPending,
		embedBeforeSearch: scan.EmbedBeforeSearch,
	}
}

// Run starts the MCP stdio server with default options.
func Run(dir string) error {
	return RunWithOptions(RunOptions{Dir: dir})
}

// RunWithOptions starts the MCP stdio server with explicit options.
func RunWithOptions(opts RunOptions) error {
	s, cleanup, err := startServer(opts, defaultDeps())
	if err != nil {
		return err
	}
	defer cleanup()
	return server.ServeStdio(s)
}

// buildMCPServer creates the MCP server and handlers without starting stdio
// transport. Returns the server, handlers, a cleanup function, and any error.
// It reads as a sequence of named steps: resolve the directory, open the index
// (rebuilding on a schema mismatch), warn on a model mismatch, build the search
// engine, start the check that keeps the index current, then assemble the
// server.
func buildMCPServer(opts RunOptions) (*server.MCPServer, *handlers, func(), error) {
	return buildMCPServerWithDeps(opts, defaultDeps())
}

// buildMCPServerWithDeps is buildMCPServer's testable core: identical
// orchestration, but the process edges arrive through d so a test can drive the
// error paths. Production calls it through buildMCPServer with defaultDeps.
func buildMCPServerWithDeps(opts RunOptions, d deps) (*server.MCPServer, *handlers, func(), error) {
	h, cleanup, err := buildHandlers(opts, d)
	if err != nil {
		return nil, nil, nil, err
	}
	s := newMCPServer()
	for _, e := range toolTable() {
		s.AddTool(e.tool, withAliasing(e.name, bindTool(h, e.handle)))
	}
	return s, h, cleanup, nil
}

// buildHandlers opens the index and starts everything the tool handlers need:
// the search engine, the check that keeps the index current and the usage
// counters. The returned cleanup stops and releases all of it.
func buildHandlers(opts RunOptions, d deps) (*handlers, func(), error) {
	diag := resolveDiag(opts)

	dir, err := resolveDir(opts, d)
	if err != nil {
		return nil, nil, err
	}

	ctx := context.Background()
	adapter, err := openIndexWithRebuild(ctx, dir, diag, d)
	if err != nil {
		return nil, nil, err
	}

	warnModelMismatch(ctx, adapter, diag)

	engine := search.BuildEngine(adapter, dir)
	counters, err := sqlite.OpenImpatient(filepath.Join(dir, ".sense", "index.db"))
	if err != nil {
		_ = adapter.Close()
		return nil, nil, fmt.Errorf("sense mcp: %w", err)
	}
	cur, err := newCurrent(ctx, dir, engine, d)
	if err != nil {
		_ = counters.Close()
		_ = adapter.Close()
		return nil, nil, err
	}
	tracker := metrics.NewTracker(counters)

	defaults := profile.DefaultParams()
	textFallback := search.NewTextFallback()

	h := &handlers{adapter: adapter, db: adapter.DB(), dir: dir, search: engine, textFallback: textFallback, current: cur, tracker: tracker, defaults: defaults, seenSymbols: make(map[int64]bool)}

	cleanup := func() {
		cur.close()
		_ = engine.Close()
		_, _ = counters.Exec("PRAGMA busy_timeout = 2000") // no query waits any more
		tracker.Close()
		_ = counters.Close()
		_ = adapter.Close()
	}

	return h, cleanup, nil
}

// newMCPServer creates the bare server, before any tool is registered.
func newMCPServer() *server.MCPServer {
	return server.NewMCPServer(
		"sense",
		version.Version,
		server.WithToolCapabilities(false),
		server.WithInstructions(serverInstructions),
	)
}

// toolEntry pairs a tool's definition with the handler method that serves it.
type toolEntry struct {
	tool   mcp.Tool
	name   string
	handle func(*handlers, context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)
}

// toolTable lists the tools every server registers, in listing order.
func toolTable() []toolEntry {
	return []toolEntry{
		{searchTool(), "sense_search", (*handlers).handleSearch},
		{graphTool(), "sense_graph", (*handlers).handleGraph},
		{blastTool(), "sense_blast", (*handlers).handleBlast},
		{conventionsTool(), "sense_conventions", (*handlers).handleConventions},
		{statusTool(), "sense_status", (*handlers).handleStatus},
	}
}

// bindTool binds a handler method to h.
func bindTool(h *handlers, handle func(*handlers, context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return h.answer(ctx, req, handle)
	}
}

// resolveDir returns the index directory, falling back to the working
// directory when Dir is blank.
func resolveDir(opts RunOptions, d deps) (string, error) {
	if opts.Dir != "" {
		return opts.Dir, nil
	}
	wd, err := d.getwd()
	if err != nil {
		return "", fmt.Errorf("sense mcp: getwd: %w", err)
	}
	return wd, nil
}

// openIndexWithRebuild opens the index and, when cli.OpenIndex reports a schema
// version mismatch, runs a fresh scan and reopens before returning. The two
// rebuild diagnostics are written to diag.
func openIndexWithRebuild(ctx context.Context, dir string, diag io.Writer, d deps) (*sqlite.Adapter, error) {
	adapter, err := d.openIndex(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("sense mcp: %w", err)
	}
	if !adapter.Rebuilt {
		return adapter, nil
	}

	_ = adapter.Close()
	_, _ = fmt.Fprintf(diag, "sense mcp: schema version mismatch — rebuilding index...\n")
	if _, err := d.scanRun(ctx, scan.Options{
		Root:              dir,
		Output:            os.Stderr,
		Warnings:          os.Stderr,
		EmbeddingsEnabled: cli.EmbeddingsEnabled(dir),
		Embed:             true,
	}); err != nil {
		return nil, fmt.Errorf("sense mcp: rebuild scan: %w", err)
	}
	adapter, err = d.openIndex(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("sense mcp: reopen after rebuild: %w", err)
	}
	_, _ = fmt.Fprintf(diag, "sense mcp: rebuild complete\n")
	return adapter, nil
}

// warnModelMismatch writes a degradation warning to diag when the index was
// embedded with a model different from the binary's. It is advisory only — the
// engine still serves the existing index.
func warnModelMismatch(ctx context.Context, adapter *sqlite.Adapter, diag io.Writer) {
	if storedModel, _ := adapter.ReadMeta(ctx, "embedding_model"); storedModel != "" && storedModel != embed.ModelID {
		_, _ = fmt.Fprintf(diag, "sense mcp: embedding model changed (index: %s, binary: %s). Search results may be degraded. Run `sense scan --rebuild` to re-embed.\n", storedModel, embed.ModelID)
	}
}
