// Package scan walks a working tree and materialises the Sense index
// on disk. For each file it detects the language by extension, parses
// with the appropriate tree-sitter grammar, runs the language's
// extractor, and writes the resulting symbols + intra-file edges into
// the SQLite adapter.
//
// Scan is deliberately single-threaded today: one parser per language
// (cached across files), one SQLite connection (serialised writes).
// Concurrency lands when profiles show contention worth paying for.
package scan

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/luuuc/sense/internal/config"
	"github.com/luuuc/sense/internal/embed"
	"github.com/luuuc/sense/internal/extract"
	_ "github.com/luuuc/sense/internal/extract/languages" // register every extractor
	"github.com/luuuc/sense/internal/flock"
	"github.com/luuuc/sense/internal/ignore"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/profile"
	"github.com/luuuc/sense/internal/resolve"
	"github.com/luuuc/sense/internal/setup"
	"github.com/luuuc/sense/internal/sqlite"
	"github.com/luuuc/sense/internal/summary"
)

// Options bounds a scan run. Zero values select sensible defaults.
//
// Output and Warnings are distinct sinks so per-file diagnostics don't
// interleave with the one-line summary:
//   - Summary (one line per run, machine-parseable) goes to Output.
//   - Per-file warnings (parse errors, read failures, etc.) go to Warnings.
//
// A caller that cares only about the summary can leave Warnings at its
// default (os.Stderr) and pipe Output on its own; callers that want a
// quiet run can redirect Warnings to io.Discard.
type Options struct {
	Root              string    // working-tree root (default: ".")
	Sense             string    // sense dir (default: "<Root>/.sense")
	Output            io.Writer // summary-line sink (default: os.Stderr)
	Warnings          io.Writer // per-file warning sink (default: os.Stderr)
	Quiet             bool      // suppress progress display and warning hints; forces non-TTY behavior
	EmbeddingsEnabled bool      // when true, embeddings are part of the index pipeline
	Embed             bool      // block until embeddings complete; requires EmbeddingsEnabled. When false, embeddings are deferred and a watermark is written for the MCP server to pick up.
	Rebuild           bool      // drop and recreate the index from source (preserving lifetime metrics) before walking, so every file is re-parsed and re-resolved even when its hash is unchanged
}

// PhaseTiming records how long each scan phase took.
type PhaseTiming struct {
	Walk              time.Duration
	RemoveStale       time.Duration
	ResolveEdges      time.Duration
	SatisfyInterfaces time.Duration
	AssociateTests    time.Duration
	NamingConventions time.Duration
	Temporal          time.Duration
	Embed             time.Duration
}

// Result summarises one scan invocation.
type Result struct {
	Files          int      // total files visited (regular files, not directories)
	Indexed        int      // files that had a registered extractor and were processed
	Changed        int      // files whose content hash changed (re-parsed)
	Skipped        int      // files skipped (unchanged hash)
	Removed        int      // files deleted from index (no longer on disk or now ignored)
	Symbols        int      // symbols written to the index
	Edges          int      // edges resolved and written to sense_edges
	Embedded       int      // symbols whose embeddings were generated/updated
	EmbeddingDebt  int      // symbols needing embeddings (deferred to background)
	Unresolved     int      // edges whose target name matched no symbol; dropped
	External       int      // edges whose import path proved the target lives outside the tree; dropped
	Ambiguous      int      // edges resolved via ambiguous (multi-match) fallback
	Warnings       int      // per-file failures logged; scan continues past them
	Failed         []string // files a live update could not read or write; it is still owed for them
	DefaultIgnored int      // directories skipped by default ignore patterns
	Duration       time.Duration
	Phases         PhaseTiming
}

// Run ensures the .sense directory and index.db exist, walks the
// working tree, parses each file with a registered extractor, and
// writes symbols + intra-file edges into the index. Returns the
// summary and any fatal error. Per-file parse/extract errors are
// non-fatal: a warning is logged, the scan continues, and the result's
// Warnings counter is incremented.
func Run(ctx context.Context, opts Options) (*Result, error) {
	h, idx, senseDir, firstRun, err := setupScan(ctx, opts)
	if err != nil {
		return nil, err
	}
	defer func() { _ = idx.Close() }()
	defer h.unlock()

	h.progress.start()
	defer h.progress.stop()

	start := time.Now()
	var phases PhaseTiming

	t0 := start
	if err := h.walkTree(h.root); err != nil {
		return nil, err
	}
	h.restampUnchanged()
	phases.Walk = time.Since(t0) - h.beginTime
	phases.RemoveStale = h.beginTime

	writeHarvestedMeta(ctx, idx, h)

	if err := h.writeLinks(true, &phases); err != nil {
		return nil, err
	}

	t0 = time.Now()
	if err := h.extractTemporalCoupling(); err != nil {
		return nil, err
	}
	phases.Temporal = time.Since(t0)
	h.unlock() // embedding takes long, and changes no symbol or link

	embeddingDebt, err := h.embedAndDefer(opts, idx, &phases)
	if err != nil {
		return nil, err
	}

	if err := finalizeScan(ctx, idx, h, senseDir); err != nil {
		return nil, err
	}

	elapsed := time.Since(start)
	res := buildResult(h, embeddingDebt, elapsed, phases)
	printScanSummary(h.out, opts, res, elapsed, phases)

	if firstRun {
		if _, serr := setup.Run(h.root, h.out, &setup.Options{CurrentOnly: true, SkipConfigured: true}); serr != nil {
			_, _ = fmt.Fprintf(h.warn, "warn: AI tool setup failed: %v\n", serr)
		}
	}

	return res, nil
}

// writeLinks runs every pass that writes links, in order, then drops the
// embeddings they outdate and marks the files of the update as linked. Full
// scans and live updates share it, so neither can miss a pass. Only a full scan
// checks Go interfaces when no Go file changed: a new version of Sense may match
// them differently.
func (h *harness) writeLinks(full bool, phases *PhaseTiming) error {
	h.progress.setPhase("Resolving edges...", 0)
	t0 := time.Now()
	if err := h.resolveLinks(); err != nil {
		return fmt.Errorf("resolve: %w", err)
	}
	phases.ResolveEdges = time.Since(t0)

	t0 = time.Now()
	if full || h.touchedLanguages["go"] {
		if err := h.satisfyInterfaces(); err != nil {
			return err
		}
	}
	phases.SatisfyInterfaces = time.Since(t0)

	h.progress.setPhase("Associating tests...", 0)
	t0 = time.Now()
	if err := h.associateTests(); err != nil {
		return fmt.Errorf("associate tests: %w", err)
	}
	phases.AssociateTests = time.Since(t0)

	t0 = time.Now()
	if err := h.namingConventionEdges(); err != nil {
		return fmt.Errorf("naming convention edges: %w", err)
	}
	phases.NamingConventions = time.Since(t0)

	if err := h.dropOutdatedEmbeddings(); err != nil {
		return fmt.Errorf("drop outdated embeddings: %w", err)
	}
	return h.finishUpdate()
}

// resolveScanPaths fills the root, sense dir, and output sinks from opts,
// applying the documented defaults: cwd for the root, $SENSE_DIR or
// <root>/.sense for the index, and os.Stderr for both sinks.
func resolveScanPaths(opts Options) (root, senseDir string, out, warn io.Writer) {
	root = opts.Root
	if root == "" {
		root = "."
	}
	senseDir = opts.Sense
	if senseDir == "" {
		if env := os.Getenv("SENSE_DIR"); env != "" {
			senseDir = env
		} else {
			senseDir = filepath.Join(root, ".sense")
		}
	}
	out = opts.Output
	if out == nil {
		out = os.Stderr
	}
	warn = opts.Warnings
	if warn == nil {
		warn = os.Stderr
	}
	return root, senseDir, out, warn
}

// setupScan resolves paths, loads config and the ignore matcher, ensures the
// .sense directory and index exist (rebuilding when asked), and assembles the
// per-scan harness. It returns the harness, the concrete index (the harness
// holds it behind the indexStore seam, but Run needs the wider adapter surface
// for the finalize/embed passes), the sense dir, and whether this is a first
// run. On any setup error the index is already closed, so Run can defer Close
// only on success.
func setupScan(ctx context.Context, opts Options) (*harness, *sqlite.Adapter, string, bool, error) {
	root, senseDir, out, warn := resolveScanPaths(opts)

	absRoot, _ := filepath.Abs(root)
	if opts.Embed {
		_, _ = fmt.Fprintf(out, "Indexing %s (with embeddings)...\n", absRoot)
	} else {
		_, _ = fmt.Fprintf(out, "Indexing %s...\n", absRoot)
	}

	cfg, err := config.Load(root)
	if err != nil {
		return nil, nil, "", false, fmt.Errorf("load config: %w", err)
	}
	if env := os.Getenv("SENSE_MAX_FILE_SIZE"); env != "" {
		if v, err := strconv.Atoi(env); err == nil && v > 0 {
			cfg.Scan.MaxFileSizeKB = v
		}
	}

	matcher, err := ignore.Build(root, cfg.Ignore)
	if err != nil {
		return nil, nil, "", false, fmt.Errorf("build ignore matcher: %w", err)
	}

	_, senseDirErr := os.Stat(senseDir)
	firstRun := os.IsNotExist(senseDirErr)
	// A linked git worktree starts from a copy of its main checkout's index
	// (default index location only), so this scan re-parses just what the
	// branch changed.
	seeded := firstRun && senseDir == filepath.Join(root, ".sense") && startsFromCopy(ctx, root)

	if err := os.MkdirAll(senseDir, 0o755); err != nil {
		return nil, nil, "", false, fmt.Errorf("create sense dir: %w", err)
	}
	if addSenseToGitignore(root) {
		_, _ = fmt.Fprintf(out, "added .sense/ to .gitignore\n")
	}

	idx, unlock, err := prepareIndex(ctx, opts, senseDir, out)
	if err != nil {
		return nil, nil, "", false, err
	}

	h := &harness{
		ctx:       ctx,
		idx:       idx,
		startedAt: time.Now(),
		// Fresh index or rebuild: every file is written this run, so the
		// index carries complete cross-file parent linkage and finalizeScan
		// may stamp it. A plain scan skips unchanged-hash files and heals
		// nothing on a pre-linkage index, so it must not stamp; nor may a
		// first run that started from a copy of the main worktree's index.
		fullyLinked:    (firstRun && !seeded) || opts.Rebuild || idx.Rebuilt,
		out:            out,
		warn:           warn,
		root:           root,
		senseDir:       senseDir,
		unlock:         unlock,
		progress:       newProgress(out, opts.Quiet),
		collector:      newWarningCollector(),
		matcher:        matcher,
		defaultMatcher: ignore.New(ignore.DefaultPatterns()...),
		maxFileSizeKB:  cfg.Scan.MaxFileSizeKB,
		seenPaths:      map[string]bool{},
		newPool:        func(n int) (*embedPool, error) { return newEmbedPool(defaultEmbedderFactory, n) },
	}
	return h, idx, senseDir, firstRun, nil
}

// prepareIndex opens (or creates) the index, reports any schema rebuild or FTS
// migration the open triggered, and applies an explicit --rebuild. It closes the
// index itself if --rebuild fails, so a setup error never leaks the handle. The
// index stays locked against other updates until unlock.
func prepareIndex(ctx context.Context, opts Options, senseDir string, out io.Writer) (idx *sqlite.Adapter, unlock func(), err error) {
	release, err := flock.Exclusive(ctx, UpdateLock(senseDir))
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if err != nil {
			release()
		}
	}()
	idx, err = sqlite.Open(ctx, filepath.Join(senseDir, "index.db"))
	if err != nil {
		return nil, nil, fmt.Errorf("open index: %w", err)
	}

	if idx.Rebuilt {
		_, _ = fmt.Fprintf(out, "schema version mismatch — rebuilding index from source\n")
	}
	if idx.FTSMigrated {
		_, _ = fmt.Fprintf(out, "migrated fts index — keyword search will repopulate during this scan\n")
	}

	// --rebuild drops the derived tables (preserving lifetime metrics) before
	// the walk, so the emptied sense_files forces every file to re-parse and
	// re-resolve even when its hash is unchanged. Skipped when Open already
	// rebuilt for a schema mismatch — that path left the same empty state.
	if opts.Rebuild && !idx.Rebuilt {
		if err := idx.Rebuild(ctx); err != nil {
			_ = idx.Close()
			return nil, nil, fmt.Errorf("rebuild index: %w", err)
		}
		_, _ = fmt.Fprintf(out, "rebuilding index from source (lifetime metrics preserved)\n")
	}
	return idx, release, nil
}

// writeHarvestedMeta persists the languages whose names the walk recorded, plus
// the detected frameworks. The names themselves are written before the files
// they came from (see recordNames). Each key is independent, so a write failure
// warns and the rest proceed. The legacy bare union keys (no language suffix)
// are deleted on every full scan so an in-place upgrade leaves no stale meta to
// mislead a human inspecting sense_meta.
func writeHarvestedMeta(ctx context.Context, idx *sqlite.Adapter, h *harness) {
	if fw := detectFrameworks(h.root); len(fw) > 0 {
		if err := idx.WriteMeta(ctx, "frameworks", frameworksJSON(fw)); err != nil {
			_, _ = fmt.Fprintf(h.warn, "warn: write frameworks meta: %v\n", err)
		}
	} else {
		_ = idx.DeleteMeta(ctx, "frameworks")
	}

	warnMetaWrite(h.warn, "harvested-langs", writeHarvestedLangs(ctx, idx, h.harvestedLangs))
	_ = idx.DeleteMeta(ctx, dispatchNamesMetaKey)
	_ = idx.DeleteMeta(ctx, mentionedNamesMetaKey)
}

// embedAndDefer runs the embedding stage. It first migrates the stored model if
// the binary's model changed, then either embeds every pending symbol now
// (opts.Embed, clearing the watermark) or, when embeddings are deferred, writes a watermark for the
// MCP server and returns the deferred-embedding debt. Returns 0 debt when
// embeddings ran synchronously or are disabled.
func (h *harness) embedAndDefer(opts Options, idx *sqlite.Adapter, phases *PhaseTiming) (int, error) {
	if !opts.EmbeddingsEnabled {
		return 0, nil
	}

	var modelMigrated bool
	if changed, merr := h.migrateEmbeddingModel(); merr != nil {
		_, _ = fmt.Fprintf(h.warn, "warn: embedding model migration: %v\n", merr)
	} else if changed {
		modelMigrated = true
		_, _ = fmt.Fprintf(h.out, "embedding model changed to %s — re-embedding all symbols\n", embed.ModelID)
	}

	if opts.Embed {
		t0 := time.Now()
		if err := h.embedSymbols(); err != nil {
			return 0, err
		}
		phases.Embed = time.Since(t0)
		if derr := idx.DeleteMeta(h.ctx, "embedding_watermark"); derr != nil {
			_, _ = fmt.Fprintf(h.warn, "warn: clear embedding watermark: %v\n", derr)
		}
		return 0, nil
	}

	if h.changed > 0 || h.outdated > 0 || modelMigrated {
		ts := time.Now().UTC().Format(time.RFC3339)
		if err := idx.WriteMeta(h.ctx, "embedding_watermark", ts); err != nil {
			_, _ = fmt.Fprintf(h.warn, "warn: write embedding watermark: %v\n", err)
		}
		if debt, derr := idx.EmbeddingDebtCount(h.ctx); derr == nil {
			return debt, nil
		}
	}
	return 0, nil
}

// wrote reports whether the scan changed what the index holds of any file.
func (h *harness) wrote() bool { return h.changed > 0 || h.removed > 0 }

// finalizeScan runs the post-derivation bookkeeping: recompute and store the
// repo profile, regenerate the summary, stamp the last-scan time, stamp the
// schema version, and flush the warning log. Only the schema stamp is fatal;
// everything else warns and continues.
func finalizeScan(ctx context.Context, idx *sqlite.Adapter, h *harness, senseDir string) error {
	if prof, perr := profile.Compute(ctx, idx.DB()); perr == nil {
		if serr := profile.Store(ctx, idx.DB(), prof); serr != nil {
			_, _ = fmt.Fprintf(h.warn, "warn: store profile: %v\n", serr)
		}
	}

	if serr := summary.StoreDescription(ctx, idx, h.root); serr != nil {
		_, _ = fmt.Fprintf(h.warn, "warn: store project description: %v\n", serr)
	}
	// A scan that wrote nothing keeps a summary that would come out the same:
	// building it is half the time of such a scan.
	if serr := summary.AfterScan(ctx, idx, senseDir, h.root, headCommit(ctx, h.root), h.wrote()); serr != nil {
		_, _ = fmt.Fprintf(h.warn, "warn: generate summary: %v\n", serr)
	}

	if err := idx.WriteMeta(ctx, "last_scan_at", time.Now().UTC().Format(time.RFC3339)); err != nil {
		_, _ = fmt.Fprintf(h.warn, "warn: write last_scan_at: %v\n", err)
	}

	// satisfy_unbudgeted records that interface satisfaction ran without the
	// old 500K interfaces×structs budget that silently skipped the whole pass
	// on big Go repos (G-2). Unlike the rebuild-gated stamps below, the
	// satisfy pass recomputes over the full symbol table on EVERY scan, so a
	// plain scan heals a blind index — the stamp writes unconditionally.
	if err := idx.WriteMeta(ctx, "satisfy_unbudgeted", "1"); err != nil {
		_, _ = fmt.Fprintf(h.warn, "warn: write satisfy_unbudgeted: %v\n", err)
	}
	// satisfy_arity records that satisfaction edges were matched on name AND
	// signature slot counts (F-31-09a): pre-fix indexes carry ~30% measured
	// compile-false edges. Same unconditional placement — a plain scan heals.
	if err := idx.WriteMeta(ctx, "satisfy_arity", "1"); err != nil {
		_, _ = fmt.Fprintf(h.warn, "warn: write satisfy_arity: %v\n", err)
	}

	if h.fullyLinked {
		if err := idx.WriteMeta(ctx, "parent_linkage", "1"); err != nil {
			_, _ = fmt.Fprintf(h.warn, "warn: write parent_linkage: %v\n", err)
		}
		// bare_call_binds records that every edge was resolved by a binary
		// that refuses bare-call→method binds (G-10). Same full-write gate:
		// a plain rescan re-resolves only changed files, so a pre-fix
		// index keeps its fabricated edges until a rebuild.
		if err := idx.WriteMeta(ctx, "bare_call_binds", "1"); err != nil {
			_, _ = fmt.Fprintf(h.warn, "warn: write bare_call_binds: %v\n", err)
		}
		// composes_go records that every Go struct's named fields were
		// extracted by a binary that emits composition edges (G-7). Same
		// full-write gate: a plain rescan re-extracts only changed files,
		// so a pre-fix index keeps its empty composed_by until a rebuild.
		if err := idx.WriteMeta(ctx, "composes_go", "1"); err != nil {
			_, _ = fmt.Fprintf(h.warn, "warn: write composes_go: %v\n", err)
		}
		// stale_pruning records that every file was written by a binary
		// whose rescans delete removed symbols and replace a file's own
		// edges. Same full-write gate: an older binary's rescans left
		// deleted methods and stale edges that only a rebuild clears.
		// sense doctor reads it.
		if err := idx.WriteMeta(ctx, "stale_pruning", "1"); err != nil {
			_, _ = fmt.Fprintf(h.warn, "warn: write stale_pruning: %v\n", err)
		}
	}

	if err := idx.StampSchemaVersion(ctx); err != nil {
		return err
	}
	h.progress.stop()

	if err := h.collector.writeLog(senseDir); err != nil {
		_, _ = fmt.Fprintf(h.warn, "warn: write warnings log: %v\n", err)
	}
	return nil
}

// buildResult assembles the run summary from the harness tallies, the deferred
// embedding debt, the elapsed time, and the per-phase timings.
func buildResult(h *harness, embeddingDebt int, elapsed time.Duration, phases PhaseTiming) *Result {
	return &Result{
		Files:          h.files,
		Indexed:        h.indexed,
		Changed:        h.changed,
		Skipped:        h.skipped,
		Removed:        h.removed,
		Symbols:        h.symbols,
		Edges:          h.edges,
		Embedded:       h.embedded,
		EmbeddingDebt:  embeddingDebt,
		Unresolved:     h.unresolved,
		External:       h.droppedExternal,
		Ambiguous:      h.ambiguous,
		Warnings:       h.collector.count(),
		DefaultIgnored: h.defaultIgnored,
		Duration:       elapsed,
		Phases:         phases,
	}
}

// printScanSummary writes the human-facing one-line summary and its conditional
// follow-ups (edges, default-ignored dirs, warnings, deferred embeddings, and
// the per-phase breakdown on runs over a second) to out.
func printScanSummary(out io.Writer, opts Options, res *Result, elapsed time.Duration, phases PhaseTiming) {
	_, _ = fmt.Fprintf(out, "scanned %d files (%d indexed, %d changed, %d skipped) in %s\n",
		res.Files, res.Indexed, res.Changed, res.Skipped, elapsed)
	if res.Edges > 0 || res.Unresolved > 0 {
		// The external count prints only when non-zero so non-Go scans keep
		// their exact historical summary line; a JUMP in this number between
		// scans of the same repo is the operator's signal that import-path
		// classification regressed.
		if res.External > 0 {
			_, _ = fmt.Fprintf(out, "edges: %d resolved, %d unresolved, %d ambiguous, %d external (dropped)\n",
				res.Edges, res.Unresolved, res.Ambiguous, res.External)
		} else {
			_, _ = fmt.Fprintf(out, "edges: %d resolved, %d unresolved, %d ambiguous\n",
				res.Edges, res.Unresolved, res.Ambiguous)
		}
	}
	if res.DefaultIgnored > 0 {
		_, _ = fmt.Fprintf(out, "skipped %d directories (default ignores: %s)\n",
			res.DefaultIgnored, strings.Join(ignore.DefaultPatterns(), ", "))
	}
	if res.Warnings > 0 && !opts.Quiet {
		_, _ = fmt.Fprintf(out, "%d warnings — see .sense/warnings.log\n", res.Warnings)
	}
	if res.EmbeddingDebt > 0 {
		_, _ = fmt.Fprintf(out, "graph, blast, and conventions ready — embeddings deferred (%d symbols)\n", res.EmbeddingDebt)
	}
	if elapsed > time.Second {
		printPhaseBreakdown(out, elapsed, phases)
	}
}

// ---- harness ----

// harness holds the per-scan state that would otherwise be passed as
// half a dozen arguments through every helper. It is not exported;
// callers stay inside Run.
//
// Scan runs as a two-phase state machine over the harness:
//
//  1. Walk phase (walkTree + writeFile): every file is parsed and its
//     symbols persisted in a per-file SQLite transaction. Each file's
//     emitted edges are buffered into pendingEdges with their source
//     id resolved locally (the source always lives in the emitting
//     file) and their target left as the qualified-name string the
//     extractor wrote.
//
//  2. Resolve phase (resolveAndWriteEdges): after every file has been
//     walked, pendingEdges is drained in one global transaction.
//     Each target name is looked up in the now-complete symbol index
//     and the resolved edge is written. Unresolved edges are dropped.
//
// This differs from the "each file's writes are one atomic unit" shape
// pitch 01-02 described: edges are no longer scoped to their emitting
// file's transaction because most of them point at targets in other
// files. The consequence is called out on resolveAndWriteEdges.
type harness struct {
	ctx       context.Context
	idx       indexStore
	out       io.Writer // summary-line sink
	warn      io.Writer // infrastructure warning sink (not per-file)
	root      string    // repository root directory
	senseDir  string    // where the index and its locks are
	unlock    func()    // releases the update lock, which Run holds
	progress  *progress
	collector *warningCollector

	matcher        *ignore.Matcher
	defaultMatcher *ignore.Matcher
	maxFileSizeKB  int
	maxFiles       int // see IncrementalOptions.MaxFiles

	// newPool opens the embedders for n symbols in pass 3: a pool of defaultEmbedderFactory's
	// (the bundled ONNX model), which a test swaps via SetEmbedderFactory, or
	// the model of the caller.
	newPool func(n int) (*embedPool, error)

	// symbolStmt is a prepared statement for WriteSymbol, created at
	// the start of walkTree and closed when walkTree returns.
	symbolStmt *sql.Stmt

	// pendingEdges holds walk-phase output for the resolve phase.
	// Empty at start, filled by writeFile, drained by
	// resolveAndWriteEdges.
	pendingEdges []pendingEdge

	// goLaneActive records (set by buildResolver) that some pending edge
	// carries an import-path annotation, so the resolve pass builds the Go
	// module table and embedding adjacency. Always false for non-Go repos
	// (TS/JS import annotations are excluded; they use their own lane).
	goLaneActive bool
	// goModules is the table collectGoModules read, once it has.
	goModules []resolve.GoModule

	// pendingParents holds symbols whose ParentQualified missed the
	// per-file map in writeFileInner (cross-file receiver methods).
	// Appended only from writeFileInner — the parse phase is parallel —
	// and drained by resolveParentLinks after the walk.
	pendingParents []pendingParent

	// fullyLinked records that this scan wrote every file (fresh index
	// or rebuild), so finalizeScan may stamp the parent_linkage meta
	// key. A plain scan skips unchanged-hash files and must not stamp:
	// it heals nothing on an index built before cross-file linkage.
	fullyLinked bool

	// indexedFiles lists every file successfully processed during
	// the walk, in visit order. The test-association post-pass
	// iterates this to pair test files with their implementation
	// files by naming convention without re-querying sense_files.
	indexedFiles []indexedFile

	// unchangedIDs lists files skipped because their content hash is
	// unchanged. restampUnchanged sets their indexed_at to startedAt, so a
	// file whose mtime moved without its content stops reading as stale.
	// startedAt is taken before any file is hashed: an edit landing
	// mid-scan keeps an mtime newer than the stamp and stays stale.
	unchangedIDs []int64
	startedAt    time.Time

	// seenPaths tracks every file path visited this walk so stale
	// entries can be detected and removed after the walk.
	seenPaths map[string]bool

	// dispatchNames accumulates each language's set of reflective
	// dispatch-target names streamed by extractors during the walk, keyed by
	// language. Written to per-language sense_meta keys after the walk so the
	// dead-code arbiter keeps a reflectively-reachable symbol open-world only
	// against its OWN language's literals. Only populated for changed files this
	// scan; merged with the persisted per-language set so an unchanged file's
	// names are not lost.
	dispatchNames map[string]map[string]struct{}

	// mentionedNames accumulates each language's broad set of bare names that
	// language's code mentions (every identifier/symbol token except definition
	// names), keyed by language. Written to per-language sense_meta keys after
	// the walk so the dead-code arbiter's soundness gate earns `dead` for a
	// symbol only when its name is mentioned nowhere in its OWN language a hidden
	// caller could be. Merged with the persisted per-language set so an unchanged
	// file's mentions survive.
	mentionedNames map[string]map[string]struct{}

	// cgoExports is the project-wide set of Go function names marked with a cgo
	// `//export` directive. Written to the cgo_exports sense_meta key so the
	// dead-code Go voice keeps a C-callable function open-world (go_cgo) rather
	// than earning it `dead` off its absent Go caller. Flat (not per-language):
	// cgo is Go-only. Only populated for changed files this scan; merged with the
	// persisted set so an unchanged file's exports are not lost.
	cgoExports map[string]struct{}

	// rustExports is the project-wide set of Rust function/static names whose
	// reachability the edge graph cannot see (`#[no_mangle]` / `#[export_name]`
	// functions, `#[no_mangle]` / `#[used]` statics). rustTestSymbols is the set
	// of Rust test-only symbol names (`#[test]` / `#[bench]`, or nested under a
	// `#[cfg(test)]` module). Both are written to flat sense_meta keys so the
	// dead-code Rust voice keeps such a symbol open-world (rust_ffi / rust_used /
	// rust_test). Flat (not per-language): these are Rust-only attributes, like
	// cgo. Merged with the persisted set so an unchanged file's names survive.
	// rustTraitMethods is the set of method names defined in `impl Trait for Type`
	// blocks (the sound trait-impl signal, including external traits).
	// rustAllowDead is the set of item names annotated `#[allow(dead_code)]` /
	// `#[allow(unused)]` (intentionally retained; never in the cargo oracle).
	rustExports      map[string]struct{}
	rustTestSymbols  map[string]struct{}
	rustTraitMethods map[string]struct{}
	rustAllowDead    map[string]struct{}

	// tsDecorated is the set of TS/JS class/method names carrying a decorator
	// (`@Component` / `@Injectable` / route-method decorators); tsDefaultExports
	// is the set of names bound by an `export default` form. Both are written to
	// flat sense_meta keys so the dead-code TS voice keeps a decorated symbol
	// open-world (ts_decorator) and labels a default export ts_default_export.
	// Flat (not per-language): these concepts span the .ts/.tsx/.js family.
	tsDecorated      map[string]struct{}
	tsDefaultExports map[string]struct{}

	// pyDecorated / pyRoutes / pyDjango are the Python decorator-reach sets
	// (any decorator; the route-decorator subset; the Django-dispatch subset),
	// and pyAllExports is the set of names modules declare public via `__all__`.
	// All four are written to flat sense_meta keys so the dead-code Python voice
	// keeps a decorated / routed / Django-dispatched / declared-public symbol
	// open-world (py_decorator / py_route / py_django / py_all_export).
	pyDecorated  map[string]struct{}
	pyRoutes     map[string]struct{}
	pyDjango     map[string]struct{}
	pyAllExports map[string]struct{}

	// lsAnnotated is the set of langspec (Java/Kotlin/C#/Scala/C++/PHP/C)
	// class/method/function names carrying any annotation or attribute. Written to
	// a flat sense_meta key so the dead-code langspec voice keeps an annotated
	// symbol open-world (ls_annotated): with no per-framework voice, a DI
	// container, test runner, or router may dispatch it with no source caller.
	lsAnnotated map[string]struct{}

	// swiftRuntime and swiftOpenTypes are the Swift names that run without being
	// written: members the runtime reaches, and types a framework may find or
	// call into. Flat sense_meta keys the dead-code Swift voice reads.
	swiftRuntime   map[string]struct{}
	swiftOpenTypes map[string]struct{}
	// swiftSignatures is the functions the Swift extensions of each file read
	// declare, with their argument labels, for the resolver.
	swiftSignatures map[string][]string
	// javaMembers is the member types the Java files read declare, by path, for
	// the resolver.
	javaMembers map[string][]extract.JavaMember
	// javaMembersBefore is those of the whole index when an update begins.
	javaMembersBefore map[string][]extract.JavaMember
	// dartFiles is what each Dart file read declares, and dartIDs the id of every
	// Dart file of the index, both by path.
	dartFiles map[string][]extract.DartFile
	dartIDs   map[string]int64
	// elixirFiles is what each Elixir file read declares, by path.
	elixirFiles map[string][]extract.ElixirFile
	// goFields and goFieldsBefore are the same for Go struct fields.
	goFields       map[string][]extract.GoField
	goFieldsBefore map[string][]extract.GoField

	// harvestedLangs is the set of languages whose mention harvest RAN this
	// scan — every indexed file whose extractor is an extract.MentionHarvester
	// marks its language here, regardless of how many names it produced. Written
	// to the harvested_langs sense_meta key so the dead-code gate can refuse
	// `dead` for a language that never harvested while still allowing it for a
	// language that harvested an empty set. Distinct from the mentionedNames
	// keyset precisely so the two can differ.
	harvestedLangs map[string]struct{}

	// changedFileIDs collects file IDs that were re-indexed this scan
	// (new or hash-changed), relinked files included.
	changedFileIDs []int64
	// relinkedIDs are the files among them whose text did not change.
	relinkedIDs map[int64]bool
	// known and touched are beginUpdate's: every file of the index before this
	// update, and the paths it writes or removes.
	known   map[string]sqlite.CachedFile
	touched map[string]bool
	// typeLinksBefore are the type links the edited files had, and relinkedTypes
	// the types whose users are linked again; see relink_types.go.
	typeLinksBefore map[sqlite.TypeLink]bool
	relinkedTypes   map[string]bool
	// outdated counts the embeddings dropped because their text changed.
	outdated int

	// fileHashes is the hash to store for each file this update marked as
	// unlinked, once its links are in; see beginUpdate.
	fileHashes map[int64]string
	beginTime  time.Duration
	// touchedLanguages are those of the files this update writes or removes.
	touchedLanguages map[string]bool
	// unwritten are the indexed files a live update does not write. A full scan
	// has all of them in indexedFiles.
	unwritten []indexedFile
	// checked are the untouched files whose links are compared with the index,
	// and written only if they differ; see recheck.go.
	checked []*storedFile

	// failed lists the files that could not be read or written.
	failed []string

	// Tallies for Result.
	files           int
	indexed         int
	changed         int
	skipped         int
	removed         int
	symbols         int
	edges           int
	embedded        int
	unresolved      int
	droppedExternal int
	ambiguous       int
	defaultIgnored  int
}

// indexedFile is the minimum the test-association pass needs to know
// about each successfully-written file: its id, relative path, and
// the language the extractor reported. Buffering these in-memory
// during the walk avoids a `SELECT * FROM sense_files` round trip
// after the fact.
type indexedFile struct {
	ID       int64
	Path     string
	Language string
}

// pendingEdge is the pre-resolution shape held in harness.pendingEdges.
// SourceID is the numeric symbol id inside the emitting file; it's
// resolved eagerly during writeFile because the source always lives
// in the file being scanned. SourceQualified + SourceParentQualified
// ride along so the resolver can apply receiver rewrites
// (`self.foo` ⇒ `Parent.foo`) without a second DB round trip.
// TargetName is the qualified-name text the extractor wrote — global
// lookup happens in resolveAndWriteEdges.
type pendingEdge struct {
	SourceID              int64
	SourceQualified       string
	SourceParentQualified string
	TargetName            string
	Kind                  model.EdgeKind
	FileID                int64
	Line                  *int
	Confidence            float64
	// TargetImportPath/TargetInPackage mirror extract.EmittedEdge: the
	// import-path annotation the resolver's Go path lane binds terminally.
	TargetImportPath string
	TargetInPackage  string
	// Field and FieldChain mirror extract.EmittedEdge: the holding field on a
	// composes edge, and a call's receiver field chain (buildFieldTypes).
	Field      string
	FieldChain string
	Labels     string // extract.EmittedEdge.Labels
	// Usings mirrors extract.EmittedEdge.Usings: the C# file's using
	// directives, which the resolver's namespace lane binds written names through.
	Usings []extract.Using
}

// request is the question pe asks the resolver.
func (pe *pendingEdge) request() resolve.Request {
	return resolve.Request{
		Target:                pe.TargetName,
		Kind:                  pe.Kind,
		SourceFileID:          pe.FileID,
		SourceQualified:       pe.SourceQualified,
		SourceParentQualified: pe.SourceParentQualified,
		BaseConfidence:        pe.Confidence,
		TargetImportPath:      pe.TargetImportPath,
		TargetInPackage:       pe.TargetInPackage,
		FieldChain:            pe.FieldChain,
		Labels:                pe.Labels,
		Usings:                pe.Usings,
	}
}

func (h *harness) addWarning(kind warningKind, format string, args ...any) {
	h.collector.add(kind, fmt.Sprintf(format, args...))
	h.progress.incWarnings()
}

// markHarvested records ex's language as one whose mention harvest ran, when ex
// is an extract.MentionHarvester. Called for every indexed file (fresh or
// cached) so the harvested_langs set reflects the index, not just this scan's
// freshly-parsed files. A non-harvesting extractor (no MentionHarvester) is a
// no-op, so its language stays absent and its symbols fail closed.
func (h *harness) markHarvested(ex extract.Extractor) {
	mh, ok := ex.(extract.MentionHarvester)
	if !ok || !mh.HarvestsMentions() {
		return
	}
	if h.harvestedLangs == nil {
		h.harvestedLangs = map[string]struct{}{}
	}
	h.harvestedLangs[ex.Language()] = struct{}{}
}

type walkEntry struct {
	path string
	rel  string
}

// walkTree is the walk phase, read as the four named steps its comments long
// described: collect the file paths, preload the incremental-skip hashes, parse
// every file in parallel, then serially account and batch-write the results. The
// per-symbol prepared statement lives for the whole walk and is torn down here so
// each phase helper can assume it is set.
func (h *harness) walkTree(root string) error {
	stmt, err := h.idx.PrepareSymbolStmt(h.ctx)
	if err != nil {
		return fmt.Errorf("prepare symbol stmt: %w", err)
	}
	defer func() { _ = stmt.Close() }()
	h.symbolStmt = stmt
	defer func() { h.symbolStmt = nil }()

	entries, err := h.collectPaths(root)
	if err != nil {
		return err
	}

	h.progress.setPhase("Scanning...", int64(len(entries)))

	hashMap, err := h.preloadHashes()
	if err != nil {
		return err
	}

	results, err := h.parseAllFiles(entries, hashMap)
	if err != nil {
		return err
	}

	write := func() error { return h.accountAndWrite(entries, results, hashMap) }
	if len(hashMap) == 0 {
		return h.idx.LoadSymbols(h.ctx, write) // nothing indexed yet: see sqlite/first_load.go
	}
	return write()
}

// collectPaths walks root depth-first and returns the regular files to parse.
// Dot-prefixed directories (.git, .vscode) and the .sense directory are always
// skipped, paths matched by the ignore matcher are skipped, and symlinks are not
// followed. It bumps h.files, h.seenPaths, and h.defaultIgnored as it goes so
// the later phases and stale-removal see the full visit set.
func (h *harness) collectPaths(root string) ([]walkEntry, error) {
	var entries []walkEntry
	werr := filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if cerr := h.ctx.Err(); cerr != nil {
			return cerr
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}

		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			rel = path
		}

		if d.IsDir() {
			if path == root {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") {
				return fs.SkipDir
			}
			if h.matcher.Match(rel, true) {
				if h.defaultMatcher.Match(rel, true) {
					h.defaultIgnored++
				}
				return fs.SkipDir
			}
			return nil
		}

		if h.matcher.Match(rel, false) {
			return nil
		}

		h.files++
		h.seenPaths[rel] = true
		entries = append(entries, walkEntry{path, rel})
		return nil
	})
	if werr != nil {
		return nil, werr
	}
	return entries, nil
}

// preloadHashes loads the persisted file-hash map once, so the parse phase can
// skip files whose content is unchanged without a per-file DB round trip.
func (h *harness) preloadHashes() (map[string]sqlite.CachedFile, error) {
	hashMap, err := h.idx.FileHashMap(h.ctx)
	if err != nil {
		return nil, fmt.Errorf("load file hashes: %w", err)
	}
	return hashMap, nil
}

// namesRecorded reports whether the index holds the names of every file in it
// (see namesRecordedMetaKey). An unreadable mark reads as absent: the cost is
// one slower scan.
func (h *harness) namesRecorded() bool {
	mark, err := h.idx.ReadMeta(h.ctx, namesRecordedMetaKey)
	return err == nil && mark != ""
}

// parseAllFiles parses and extracts every entry in parallel, returning a result
// slice positionally aligned with entries (results[i] is entries[i]'s result, or
// nil when the file was unchanged, unknown, or failed to parse). The contract
// this preserves exactly — the no-gos depend on it — is:
//   - bounded fan-out: runtime.NumCPU() workers, no more;
//   - deterministic ordering: each goroutine writes only its own results[i] slot
//     (never a reordering channel-collect), so the result order is the entry
//     order and no lock is needed;
//   - per-file panic isolation: parseFileStandalone recovers an extractor panic
//     (tree-sitter on a malformed CST is real), so one bad file is skipped, not
//     the scan. The goroutines therefore never return an error; the only error
//     g.Wait can surface is context cancellation.
func (h *harness) parseAllFiles(entries []walkEntry, hashMap map[string]sqlite.CachedFile) ([]*fileResult, error) {
	known := hashMap
	if !h.namesRecorded() {
		known = nil // parse the unchanged files too, for their names alone
	}
	results := make([]*fileResult, len(entries))
	g, gctx := errgroup.WithContext(h.ctx)
	g.SetLimit(runtime.NumCPU())

	for i, entry := range entries {
		g.Go(func() error {
			fr := parseFileStandalone(gctx, entry.path, entry.rel, known, h.maxFileSizeKB, h.collector, h.progress)
			if cached, ok := hashMap[entry.rel]; ok && fr != nil && fr.Hash != "" && fr.Hash == cached.Hash {
				fr.Unchanged = true
			}
			results[i] = fr
			h.progress.inc()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return results, nil
}

// accountAndWrite is the serial phase: it folds every parsed file's harvested
// names into the project-wide sets and records them, then walks the parse
// results in entry order, accounts for files whose hash was unchanged, removes
// the files that are gone, and writes the others in batched transactions, with
// the unchanged ones whose links they may alter.
func (h *harness) accountAndWrite(entries []walkEntry, results []*fileResult, hashMap map[string]sqlite.CachedFile) error {
	for _, fr := range results {
		if fr != nil {
			h.partitionHarvestedNames(fr)
		}
	}
	if err := h.recordNames(); err != nil {
		return err
	}
	if err := h.idx.WriteMeta(h.ctx, namesRecordedMetaKey, "1"); err != nil {
		return fmt.Errorf("mark names recorded: %w", err)
	}

	var changed []*fileResult
	var cached []string
	for i, fr := range results {
		rel := entries[i].rel
		if fr != nil && fr.Generated {
			// Not indexed, and removed from the visit set so any rows a
			// pre-hygiene scan wrote are evicted with the files that are gone.
			delete(h.seenPaths, rel)
			continue
		}
		if fr == nil || fr.Oversize || fr.Unchanged {
			cached = append(cached, rel)
			continue
		}
		h.markHarvested(extensionOf(rel))
		changed = append(changed, fr)
	}

	gone := h.unseen(hashMap)
	h.removed = len(gone)

	relinked, err := h.beginUpdate(changed, gone, hashMap)
	if err != nil {
		return err
	}
	written := make(map[string]bool, len(relinked))
	for _, fr := range relinked {
		written[fr.Rel] = true
	}
	for _, rel := range cached {
		h.accountCachedFile(rel, extensionOf(rel), hashMap, written[rel])
	}
	return h.writeBatches(append(changed, relinked...))
}

// unseen returns the indexed files the walk did not meet.
func (h *harness) unseen(indexed map[string]sqlite.CachedFile) []string {
	var out []string
	for rel := range indexed {
		if !h.seenPaths[rel] {
			out = append(out, rel)
		}
	}
	slices.Sort(out)
	return out
}

func extensionOf(rel string) extract.Extractor {
	return extract.ForFile(rel)
}

// writeBatches writes files in transactions of batchSize.
func (h *harness) writeBatches(files []*fileResult) error {
	for batch := range slices.Chunk(files, batchSize) {
		if err := h.flushBatch(batch); err != nil {
			return err
		}
	}
	return nil
}

// accountCachedFile records a file the parse phase skipped because its content
// hash was unchanged. It is still indexed — its symbols persist from a prior
// scan — so it counts toward skipped/indexed, joins indexedFiles for the
// test-association pass, and marks its language harvested so the dead-code gate
// still sees that language. A file with no registered extractor or no cached row
// is a no-op. relinked says the file is written again for its links, which
// lists and stamps it.
func (h *harness) accountCachedFile(rel string, ex extract.Extractor, hashMap map[string]sqlite.CachedFile, relinked bool) {
	if ex == nil {
		return
	}
	cached, ok := hashMap[rel]
	if !ok || cached.ID <= 0 {
		return
	}
	h.skipped++
	h.indexed++
	h.markHarvested(ex)
	if relinked {
		return
	}
	h.indexedFiles = append(h.indexedFiles, indexedFile{
		ID: cached.ID, Path: rel, Language: ex.Language(),
	})
	h.unchangedIDs = append(h.unchangedIDs, cached.ID)
}

// restampUnchanged writes startedAt as indexed_at for every file the walk
// skipped as unchanged. A failure only leaves those files reading stale, so
// it warns rather than failing the scan.
func (h *harness) restampUnchanged() {
	if len(h.unchangedIDs) == 0 {
		return
	}
	if err := h.idx.StampFiles(h.ctx, h.unchangedIDs, h.startedAt); err != nil {
		h.addWarning(warnWriteFailed, "restamp unchanged files (%v)", err)
	}
}

// flushBatch writes a batch of parsed file results in a single transaction.
// If any file's write fails, the entire batch rolls back and the failing
// file is excluded; remaining files are retried in a new batch.
func (h *harness) flushBatch(batch []*fileResult) error {
	// Snapshot slice lengths so we can undo in-memory appends on rollback.
	snapEdges := len(h.pendingEdges)
	snapIndexed := len(h.indexedFiles)
	snapChanged := len(h.changedFileIDs)
	snapParents := len(h.pendingParents)

	var totalSyms, totalFiles int
	failedIdx := -1
	err := h.idx.InTx(h.ctx, func() error {
		for i, fr := range batch {
			syms, err := h.writeFileInner(fr)
			if err != nil {
				failedIdx = i
				return fmt.Errorf("%s: %w", fr.Rel, err)
			}
			if !fr.Relinked {
				totalSyms += syms
				totalFiles++
			}
		}
		return nil
	})
	if err != nil && failedIdx >= 0 {
		// Transaction rolled back — undo in-memory appends from writeFileInner.
		h.pendingEdges = h.pendingEdges[:snapEdges]
		h.indexedFiles = h.indexedFiles[:snapIndexed]
		h.changedFileIDs = h.changedFileIDs[:snapChanged]
		h.pendingParents = h.pendingParents[:snapParents]

		h.addWarning(warnWriteFailed, "%s (%v)", batch[failedIdx].Rel, err)
		h.failed = append(h.failed, batch[failedIdx].Rel)
		retry := make([]*fileResult, 0, len(batch)-1)
		for i, fr := range batch {
			if i != failedIdx {
				retry = append(retry, fr)
			}
		}
		if len(retry) > 0 {
			return h.flushBatch(retry)
		}
		return nil
	}
	if err != nil {
		return err
	}
	h.keepHashes(h.indexedFiles[snapIndexed:], batch)
	h.symbols += totalSyms
	h.indexed += totalFiles
	h.changed += totalFiles
	return nil
}

// fileResult holds the output of parseFile — everything needed to
// persist a file's symbols and edges without re-reading or re-parsing.
type fileResult struct {
	Rel string
	// Generated marks a file carrying the generated-code marker: never
	// indexed, and evicted if a prior scan indexed it. All other fields
	// are zero when set.
	Generated bool
	// Oversize marks a file over the size limit: not indexed, its rows from a
	// smaller version kept. Only MentionedNames is set.
	Oversize bool
	// Unchanged marks a file parsed for its names alone: the index already
	// holds this version of it.
	Unchanged bool
	// Relinked marks an unchanged file written again because it mentions a name
	// another file's change gave a new meaning; see beginUpdate.
	Relinked          bool
	Language          string
	Source            []byte
	Hash              string
	Symbols           []extract.EmittedSymbol
	Edges             []extract.EmittedEdge
	DispatchNames     []string
	MentionedNames    []string
	CgoExports        []string
	RustExports       []string
	RustTestSymbols   []string
	RustTraitMethods  []string
	RustAllowDead     []string
	TSDecorated       []string
	TSDefaultExports  []string
	PyDecorated       []string
	PyRoutes          []string
	PyDjango          []string
	PyAllExports      []string
	LangspecAnnotated []string
	SwiftRuntime      []string
	SwiftOpenTypes    []string
	SwiftSignatures   []string
	JavaMembers       []extract.JavaMember
	DartFile          *extract.DartFile
	ElixirFile        *extract.ElixirFile
	GoFields          []extract.GoField
	// ParseErrors marks a best-effort extraction from a tree with syntax
	// errors (often a half-written save). Its symbols are written but the
	// file's missing ones are not pruned, so callers elsewhere keep their
	// edges until the file parses cleanly again.
	ParseErrors bool
}

// 100 files per SQLite transaction amortizes BEGIN/COMMIT overhead (~10x
// throughput gain) without risking large rollbacks on mid-batch failure.
const batchSize = 100

// processFiles is RunIncremental's pipeline: read the files in parallel, skip
// those whose hash did not change, record the names, and only then write. A
// file's own failure is soft, a warning. A failure to record names writes none
// of the files, so the next update or scan still sees them as changed. removed
// files leave the index, and files an earlier update left unfinished are done
// again.
func (h *harness) processFiles(root string, rels, removed []string) error {
	known, err := h.preloadHashes()
	if err != nil {
		return err
	}
	removed = slices.DeleteFunc(slices.Clone(removed), func(rel string) bool {
		_, indexed := known[rel]
		return !indexed
	})
	rels = slices.Concat(rels, unfinished(root, known, rels, removed))
	results, err := h.parseUpdate(root, rels, known)
	if err != nil {
		return err
	}
	var changed []*fileResult
	for _, r := range results {
		switch {
		case r.unread:
			h.failed = append(h.failed, r.rel)
		case r.unchanged:
			h.skipped++
			h.indexed++
			h.unchangedIDs = append(h.unchangedIDs, known[r.rel].ID)
		}
		if r.file == nil {
			continue
		}
		h.partitionHarvestedNames(r.file)
		if r.file.Generated {
			// Evict it: a file regenerated with the marker leaves the index.
			if _, indexed := known[r.rel]; indexed {
				removed = append(removed, r.rel)
			}
		} else if !r.file.Oversize {
			changed = append(changed, r.file)
		}
	}
	if n := len(changed) + len(removed); h.maxFiles > 0 && n > h.maxFiles {
		return &TooManyFilesError{n}
	}
	if err := h.recordNames(); err != nil {
		return err
	}
	relinked, err := h.beginUpdate(changed, removed, known)
	if err != nil {
		return err
	}
	h.removed = len(removed)
	if err := h.writeBatches(append(changed, relinked...)); err != nil {
		return err
	}
	h.listUnwritten(known, removed)
	return nil
}

// listUnwritten lists the indexed files a live update leaves alone.
func (h *harness) listUnwritten(known map[string]sqlite.CachedFile, removed []string) {
	skip := make(map[string]bool, len(h.indexedFiles)+len(removed))
	for _, f := range h.indexedFiles {
		skip[f.Path] = true
	}
	for _, rel := range removed {
		skip[rel] = true
	}
	for rel, f := range known {
		if ex := extensionOf(rel); ex != nil && !skip[rel] {
			h.unwritten = append(h.unwritten, indexedFile{ID: f.ID, Path: rel, Language: ex.Language()})
		}
	}
}

// writeFileInner persists one file's symbols and buffers its edges.
// Must be called inside an active transaction. Returns the number of
// symbols written. The file's hash stays blank until finishUpdate: its links
// are not in yet.
func (h *harness) writeFileInner(fr *fileResult) (int, error) {
	fileID, err := h.idx.WriteFile(h.ctx, &model.File{
		Path:      fr.Rel,
		Language:  fr.Language,
		Symbols:   len(fr.Symbols),
		IndexedAt: h.startedAt.UTC(),
	})
	if err != nil {
		return 0, fmt.Errorf("write file: %w", err)
	}

	idByQualified := make(map[string]int64, len(fr.Symbols))
	ids := make([]int64, len(fr.Symbols))
	for i, s := range fr.Symbols {
		var parentID *int64
		if s.ParentQualified != "" {
			if pid, ok := idByQualified[s.ParentQualified]; ok {
				parentID = &pid
			}
		}

		row := &model.Symbol{
			FileID:     fileID,
			Name:       s.Name,
			Qualified:  s.Qualified,
			Kind:       s.Kind,
			Visibility: s.Visibility,
			Receiver:   s.Receiver,
			ParentID:   parentID,
			LineStart:  s.LineStart,
			LineEnd:    s.LineEnd,
			Docstring:  capDocstring(s.Docstring),
			Snippet:    snippetForLine(fr.Source, s.LineStart),
		}
		var id int64
		var werr error
		if h.symbolStmt != nil {
			id, werr = sqlite.ExecSymbolStmt(h.ctx, h.symbolStmt, row)
		} else {
			id, werr = h.idx.WriteSymbol(h.ctx, row)
		}
		if werr != nil {
			return 0, fmt.Errorf("write symbol %q: %w", s.Qualified, werr)
		}
		idByQualified[s.Qualified] = id
		ids[i] = id
	}

	if err := h.pruneRemovedSymbols(fr, fileID, idByQualified); err != nil {
		return 0, err
	}

	if err := h.storeRefs(fileID, fr); err != nil {
		return 0, err
	}
	refs, parents := pendingLinks(fileID, fr, ids)
	h.pendingEdges = append(h.pendingEdges, refs...)
	h.pendingParents = append(h.pendingParents, parents...)
	h.indexedFiles = append(h.indexedFiles, indexedFile{ID: fileID, Path: fr.Rel, Language: fr.Language})
	h.changedFileIDs = append(h.changedFileIDs, fileID)
	return len(fr.Symbols), nil
}

// pruneRemovedSymbols deletes the file's symbols this parse no longer
// produced (a deleted or renamed method), after the fresh ones were written.
// A parse with syntax errors prunes nothing: its best-effort extraction may
// be missing symbols that still exist, and pruning them would cut the edges
// of callers in files this scan does not touch.
func (h *harness) pruneRemovedSymbols(fr *fileResult, fileID int64, idByQualified map[string]int64) error {
	if fr.ParseErrors {
		return nil
	}
	keep := make([]int64, 0, len(idByQualified))
	for _, id := range idByQualified {
		keep = append(keep, id)
	}
	if err := h.idx.PruneFileSymbols(h.ctx, fileID, keep); err != nil {
		return fmt.Errorf("prune symbols: %w", err)
	}
	return nil
}

// baseLink is one superclass of one class, and the file that says so.
type baseLink struct {
	child, base, path string
	childID, baseID   int64
}

// buildAncestry derives the class-ancestry map (child qualified name → direct
// superclass qualified names), so the resolver can bind an inherited-method call
// (`Sub#m` with no own `Sub#m`) to the nearest `Ancestor#m`. The files just
// parsed give theirs as pending edges, unread adds the Swift files this scan did
// not read (syncSwiftFacts), and persisted those of every other language.
//
// A pending base goes by the name of the class it resolves to, as a persisted
// one does, not as written: `Tar < Strategy` inside Compression has
// Compression::Strategy as base. Bases are listed by file, so a class opened
// in several gives the same list whichever were parsed.
func (h *harness) buildAncestry(ix *resolve.Index, refs []model.SymbolRef, unread []pendingEdge, persisted []baseLink) map[string][]string {
	paths := make(map[int64]string, len(h.indexedFiles))
	for _, f := range h.indexedFiles {
		paths[f.ID] = f.Path
	}
	qualified := make(map[int64]string, len(refs))
	for _, r := range refs {
		qualified[r.ID] = r.Qualified
		paths[r.FileID] = r.Path
	}
	links := persisted
	var late []*pendingEdge
	for _, refs := range []iter.Seq[*pendingEdge]{h.refsAtHand(), pointers(unread)} {
		for pe := range refs {
			if pe.Kind != model.EdgeInherits || pe.SourceQualified == "" || pe.TargetName == "" {
				continue
			}
			var baseID int64
			base := ix.BaseName(pe.FileID, pe.SourceQualified, pe.TargetName, pe.Usings)
			if !ix.IsSwiftFile(pe.FileID) {
				r, ok := ix.Resolve(pe.request())
				if !ok {
					late = append(late, pe)
					continue // a base outside the repo has no methods to find
				}
				base, baseID = qualified[r.SymbolID], r.SymbolID
			}
			links = append(links, baseLink{pe.SourceQualified, base, paths[pe.FileID], pe.SourceID, baseID})
		}
	}
	slices.SortStableFunc(links, func(a, b baseLink) int { return model.CompareWalk(a.path, b.path) })
	ancestry := map[string][]string{}
	for _, l := range links {
		ix.AddJavaParent(l.childID, l.baseID)
		ix.AddTSParent(l.childID, l.baseID)
		ancestry[l.child] = append(ancestry[l.child], l.base)
	}
	// A Java class may extend one the class around it inherits
	// (`class Nested extends Inner`, Inner declared in the parent of Outer):
	// found only now that Outer has its parents.
	for _, pe := range late {
		if !ix.IsJavaFile(pe.FileID) {
			continue
		}
		if r, ok := ix.Resolve(pe.request()); ok {
			ix.AddJavaParent(pe.SourceID, r.SymbolID)
			ancestry[pe.SourceQualified] = append(ancestry[pe.SourceQualified], qualified[r.SymbolID])
		}
	}
	return ancestry
}

// persistedBases loads the superclasses the index holds for the files this scan
// did not read. Swift keeps its own table, and a Go type's inherits links are
// the interfaces it satisfies.
func (h *harness) persistedBases(refs []model.SymbolRef) ([]baseLink, error) {
	edges, err := h.idx.EdgesOfKind(h.ctx, model.EdgeInherits)
	if err != nil {
		return nil, fmt.Errorf("load superclasses: %w", err)
	}
	atHand := h.filesAtHand()
	byID := make(map[int64]model.SymbolRef, len(refs))
	for _, r := range refs {
		byID[r.ID] = r
	}
	var bases []baseLink
	for _, e := range edges {
		if e.SourceID == nil || atHand[e.FileID] {
			continue
		}
		child := byID[*e.SourceID]
		if child.Language == "go" || child.Language == "swift" {
			continue
		}
		bases = append(bases, baseLink{child.Qualified, byID[e.TargetID].Qualified, child.Path, child.ID, e.TargetID})
	}
	return bases, nil
}

// resolveAndWriteEdges is the resolve phase: after walkTree has
// visited every file and written every symbol, drain pendingEdges
// into sense_edges by feeding each pending edge through the
// resolve.Index.
//
// The resolver does the heavy lifting: exact qualified lookup,
// same-file scope preference on ambiguity, receiver rewrites for
// `self.` / `Self::` targets, and a calls-only unqualified fallback.
// This function is the glue that loads the name index once, iterates
// the buffer, and persists resolved matches in one commit.
//
// Operational contract: the entire drain runs in one SQLite
// transaction. A crash or cancellation between the symbol-write
// phase and the commit here leaves symbols persisted and edges
// missing; because `sense scan` is idempotent, a re-run converges.
// This is the trade-off for cross-file resolution — the per-file
// edge atomicity that pitch 01-02 described no longer holds, and
// most edges couldn't honour it anyway since their targets live
// outside the emitting file.
//
// Scale assumption: the whole pending buffer fits in memory and the
// single commit is reasonable at pitch-target sizes (≤30K symbols,
// ≤120K edges ⇒ low-MB range, commits in milliseconds). Much larger
// repos will want a batched commit strategy; not this card's job.
func (h *harness) resolveAndWriteEdges() error {
	// Before the early return: a file edited down to no edges must still
	// replace what is stored of it (file_table.go).
	ts := h.syncTSTables()
	swift := h.syncSwiftFacts()
	java := h.syncJavaMembers()
	dart := h.syncDartFiles()
	elixir := h.syncElixirFiles()
	goFields := h.syncGoFields()
	if len(h.pendingEdges) == 0 && len(h.checked) == 0 {
		if len(h.changedFileIDs) == 0 {
			return nil
		}
		// A changed file can lose every edge; its old ones still go.
		return h.idx.InTx(h.ctx, func() error {
			return h.idx.DeleteParsedEdges(h.ctx, h.changedFileIDs)
		})
	}
	refs, err := h.idx.SymbolRefs(h.ctx)
	if err != nil {
		return fmt.Errorf("load symbols for edge resolution: %w", err)
	}
	bases, err := h.persistedBases(refs)
	if err != nil {
		return err
	}
	resolver := h.buildResolver(refs, ts, swift, bases)
	fields, err := h.buildFieldTypes(refs, resolver)
	if err != nil {
		return err
	}
	resolver.WithFieldTypes(fields).WithJavaMembers(java).WithGoFields(goFields)
	h.attachDart(resolver, dart)
	attachElixir(resolver, elixir)

	qualByID := make(map[int64]string, len(refs))
	for _, ref := range refs {
		qualByID[ref.ID] = ref.Qualified
	}
	st := &edgeResolveState{
		resolver:     resolver,
		qualByID:     qualByID,
		swiftWritten: map[edgeKey]float64{},
	}
	err = h.idx.InTx(h.ctx, func() error { return h.writeEdges(st) })
	if err != nil {
		return err
	}
	h.edges += st.written
	h.unresolved += st.drops.unresolved
	h.droppedExternal += st.drops.external
	h.ambiguous += st.ambiguous
	return nil
}

// writeEdges replaces the edges of the changed files, and of the checked ones that
// have others now, in one transaction.
func (h *harness) writeEdges(st *edgeResolveState) error {
	// The changed files' own edges are rewritten below from the fresh
	// parse: delete the old ones in the same transaction.
	if err := h.idx.DeleteParsedEdges(h.ctx, h.changedFileIDs); err != nil {
		return err
	}
	edgeStmt, serr := h.idx.PrepareEdgeStmt(h.ctx)
	if serr != nil {
		return fmt.Errorf("prepare edge stmt: %w", serr)
	}
	defer func() { _ = edgeStmt.Close() }()
	st.edgeStmt = edgeStmt

	// Phase 1: includes edges resolve and write first: their resolved
	// pairs, unioned with the persisted adjacency, are the Go embedding
	// map phase 2's method calls walk. Non-Go scans skip the union (no
	// pending edge carries an import annotation) and both phases behave
	// as the single loop always did.
	if err := h.resolveIncludesPhase(st); err != nil {
		return err
	}

	// The resolver now knows all it will: tell which untouched files have
	// other links than the index, and write them along.
	if err := h.takeDiffering(st); err != nil {
		return err
	}

	// Phase 2: everything else.
	for _, pe := range h.pendingEdges {
		if pe.Kind == model.EdgeIncludes {
			continue
		}
		if _, err := h.resolveOnePending(st, pe); err != nil {
			return err
		}
	}
	return h.idx.WriteCallTypes(h.ctx, st.callTypes.known())
}

// edgeResolveState bundles the resolve pass's per-edge loop state so the
// includes-first and remainder phases run an identical body.
type edgeResolveState struct {
	resolver           *resolve.Index
	edgeStmt           *sql.Stmt
	qualByID           map[int64]string
	written, ambiguous int
	drops              dropCounts
	// swiftWritten is the confidence each Swift edge was last written at; see
	// writeResolvedEdge.
	swiftWritten map[edgeKey]float64
	callTypes    callTypes
}

// edgeKey is what makes a row of sense_edges unique.
type edgeKey struct {
	sourceID, targetID int64
	kind               model.EdgeKind
	fileID             int64
}

// resolveIncludesPhase resolves and writes every pending includes edge, and,
// when the Go path lane is active, attaches the embedding adjacency to the
// resolver: persisted includes edges (excluding files re-scanned this run,
// whose DB rows may be stale pre-edit state) unioned with the pairs this
// phase just resolved. Built from resolved symbol pairs, the map admits only
// binds the path lane verified: a stdlib/third-party embed was dropped and
// contributes no hop, and satisfaction edges (inherits kind) never enter.
func (h *harness) resolveIncludesPhase(st *edgeResolveState) error {
	var goEmb map[string][]string
	if h.goLaneActive {
		var err error
		if goEmb, err = h.dbGoEmbeddings(st.qualByID); err != nil {
			return err
		}
	}
	for _, pe := range h.pendingEdges {
		if pe.Kind != model.EdgeIncludes {
			continue
		}
		targetID, err := h.resolveOnePending(st, pe)
		if err != nil {
			return err
		}
		if targetID != 0 && goEmb != nil {
			src, dst := st.qualByID[pe.SourceID], st.qualByID[targetID]
			if src != "" && dst != "" {
				goEmb[src] = append(goEmb[src], dst)
			}
		}
	}
	if goEmb != nil {
		st.resolver.WithGoEmbeddings(goEmb)
	}
	return nil
}

// dbGoEmbeddings loads the persisted includes adjacency (embedder qualified
// name → embedded qualified names) for the walk map. Edges owned by files
// re-scanned this run are excluded: their fresh rows are in pendingEdges and
// their DB rows may reflect the pre-edit file.
func (h *harness) dbGoEmbeddings(qualByID map[int64]string) (map[string][]string, error) {
	m := map[string][]string{}
	edges, err := h.idx.EdgesOfKind(h.ctx, model.EdgeIncludes)
	if err != nil {
		return nil, fmt.Errorf("load includes adjacency: %w", err)
	}
	changed := make(map[int64]bool, len(h.changedFileIDs))
	for _, id := range h.changedFileIDs {
		changed[id] = true
	}
	for _, e := range edges {
		if e.SourceID == nil || changed[e.FileID] {
			continue
		}
		src, dst := qualByID[*e.SourceID], qualByID[e.TargetID]
		if src != "" && dst != "" {
			m[src] = append(m[src], dst)
		}
	}
	return m, nil
}

// resolveOnePending resolves and writes one pending edge, returning the
// bound target symbol id (0 when the edge dropped).
func (h *harness) resolveOnePending(st *edgeResolveState, pe pendingEdge) (int64, error) {
	req := pe.request()
	// A dispatch reaches every receiver's copy of its message symbol.
	if refs, ok := st.resolver.DispatchTargets(req); ok {
		if len(refs) == 0 {
			st.drops.record(false)
			return 0, nil
		}
		for _, ref := range refs {
			if err := h.writeResolvedEdge(st, pe, ref.ID, pe.Confidence); err != nil {
				return 0, err
			}
		}
		return refs[0].ID, nil
	}
	r, ok := st.resolver.Resolve(req)
	if !ok {
		// A Go value that names no function was no link to begin with.
		if pe.Kind != model.EdgeReferences || !st.resolver.IsGoFile(pe.FileID) {
			st.drops.record(r.External)
		}
		return 0, nil
	}
	if r.Ambiguous {
		st.ambiguous++
	}
	st.callTypes.add(st.resolver, &pe, r)
	return r.SymbolID, h.writeResolvedEdge(st, pe, r.SymbolID, r.Confidence)
}

// writeResolvedEdge persists one resolved edge of pe. Two calls from one
// symbol to another share a row and the last written wins, so a Swift guess
// is skipped once a surer call has bound the same pair: in
// `Order.fixture(items: .fixture())` only the first names its type.
func (h *harness) writeResolvedEdge(st *edgeResolveState, pe pendingEdge, targetID int64, confidence float64) error {
	edge := &model.Edge{
		SourceID:   int64Ptr(pe.SourceID),
		TargetID:   targetID,
		Kind:       pe.Kind,
		FileID:     pe.FileID,
		Line:       pe.Line,
		Confidence: confidence,
	}
	if st.resolver.IsSwiftFile(pe.FileID) || st.resolver.IsDartFile(pe.FileID) {
		key := edgeKey{pe.SourceID, targetID, pe.Kind, pe.FileID}
		if confidence < st.swiftWritten[key] {
			return nil
		}
		st.swiftWritten[key] = confidence
	}
	if edge.SourceID != nil {
		if werr := sqlite.ExecEdgeStmt(h.ctx, st.edgeStmt, edge); werr != nil {
			return fmt.Errorf("write edge source=%d target=%s: %w", pe.SourceID, pe.TargetName, werr)
		}
	} else {
		if _, werr := h.idx.WriteEdge(h.ctx, edge); werr != nil {
			return fmt.Errorf("write edge source=%d target=%s: %w", pe.SourceID, pe.TargetName, werr)
		}
	}
	st.written++
	return nil
}

// dropCounts separates the two ok=false outcomes of Resolve: a name that
// matched nothing (unresolved) and a target the path lane proved external.
type dropCounts struct {
	unresolved int
	external   int
}

func (d *dropCounts) record(external bool) {
	if external {
		d.external++
		return
	}
	d.unresolved++
}

// buildResolver assembles the resolve pass's Index: the name maps from refs,
// the inherits ancestry, and, only when some pending edge carries an
// import-path annotation, the go.mod module table and/or the TS/JS module table
// (each disk walk is skipped entirely when no edge of its language needs it).
func (h *harness) buildResolver(refs []model.SymbolRef, ts *tsTables, swift swiftFacts, bases []baseLink) *resolve.Index {
	langs := make(map[int64]string, len(h.indexedFiles))
	for _, f := range h.indexedFiles {
		langs[f.ID] = f.Language
	}
	resolver := resolve.NewIndex(refs).WithFileLanguages(langs)
	if files := h.swiftFiles(); len(files) > 0 {
		resolver.WithSwift(files, h.collectSwiftPackages()).WithSwiftSignatures(swift.signatures)
	}
	resolver.WithInheritance(h.buildAncestry(resolver, refs, swift.unread, bases))
	h.goLaneActive = false
	tsLane, rustLane := false, false
	for pe := range h.refsAtHand() {
		if pe.TargetImportPath == "" {
			// The type of a field may be of another package.
			h.goLaneActive = h.goLaneActive || pe.FieldChain != "" && resolver.IsGoFile(pe.FileID)
			continue
		}
		switch {
		case resolver.IsTSJSFile(pe.FileID):
			tsLane = true
		case resolver.IsRustFile(pe.FileID):
			rustLane = true
		default:
			h.goLaneActive = true
		}
	}
	if rustLane {
		crates, outside := h.collectRustCrates()
		resolver.WithRustCrates(crates, outside)
	}
	if h.goLaneActive {
		resolver.WithGoModules(h.collectGoModules())
	}
	if tsLane && ts != nil {
		resolver.WithTSFiles(ts.files).WithTSModules(h.collectTSModules()).WithTSReexports(ts.reexports)
	}
	return resolver
}
