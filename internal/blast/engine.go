// Package blast computes a symbol's blast radius: the set of symbols
// that would be affected (directly or indirectly) if the subject
// changed. The traversal is a reverse-direction BFS on structural
// edges (calls, inherits, includes, composes, temporal, tests) with
// confidence decay as the primary depth control and MaxHops as a
// hard cap.
//
// The engine reads through a plain *sql.DB handle so it can be used
// by any SQLite consumer (CLI in 01-04, MCP server in 01-05, or
// future watch-mode tooling) without coupling to the sqlite.Adapter
// write path.
//
// Cards 11 (risk formula) and 12 (test association) fill their parts
// of the Result — risk classification and the AffectedTests list.
// This card exposes the Result shape and wires the BFS so those
// follow-ons are additive.
package blast

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

const defaultMaxResults = 100

// MaxFrontierWidth caps BFS frontier per hop — distinct from the SQL batch chunk (500).
const MaxFrontierWidth = 500

// defaultMaxHops matches the pitch's acceptance-criterion call:
// Options{MaxHops: 3, IncludeTests: true}. Callers that pass
// MaxHops: 0 get three hops of traversal — deep enough to be useful
// for blast-radius questions, shallow enough to stay fast on a 30K
// symbol graph.
const defaultMaxHops = 3

const defaultMinConfidence = 0.5

// Options bounds a blast computation. The zero-value Options{} is a
// valid "give me sensible defaults" request:
//
//   - MaxHops 0 (unset) ⇒ three hops. MaxHops is a hard cap kept for
//     backward compatibility; confidence decay is the primary depth
//     control.
//   - MinConfidence 0 (unset) ⇒ 0.5. This is the cumulative path
//     confidence threshold: at each BFS hop the edge confidence is
//     multiplied into the running product, and traversal stops when
//     the product drops below this value.
//   - IncludeTests false ⇒ AffectedTests stays empty and callers living
//     in test files are dropped from the caller sets; callers opt in.
type Options struct {
	MaxHops       int
	MinConfidence float64
	MaxResults    int
	IncludeTests  bool
	// RetainedOffset skips that many rows of the retention ring, which is
	// returned in a total order (see orderRetained). It pages ONLY the ring:
	// a ring larger than the cap used to be silently trimmed, and a large
	// truncated list is the shape that costs an agent its trust in the whole
	// group (measured on teleport: 100 of 455 shown, 135 hidden). The caller
	// lists are unaffected: they carry their own magnitude fields.
	RetainedOffset int
}

// Tier classifies a blast result by its relevance to breakage.
type Tier int

const (
	TierBreaks     Tier = 1 // Direct API consumers — calls/temporal edges
	TierReferences Tier = 2 // Associations, composition, inheritance — reference but unlikely to break
	TierTests      Tier = 3 // Test code exercising the symbol
)

// classifyTier maps an edge kind to its relevance tier.
func classifyTier(edgeKind string) Tier {
	switch edgeKind {
	case "calls", "temporal", "member", "references":
		return TierBreaks
	case "tests":
		return TierTests
	default:
		return TierReferences
	}
}

// shouldExpandChildren returns true for concrete type kinds (class, type)
// whose methods should be added to the BFS seed set. Modules and interfaces
// are excluded: interface children are method signatures (not implementations),
// and module children are part of the definition (not consumers).
func shouldExpandChildren(kind model.SymbolKind) bool {
	switch kind {
	case model.KindClass, model.KindType:
		return true
	default:
		return false
	}
}

// ImportersCap bounds the ImportersNotReached list. Past it the list is SUPPRESSED
// rather than truncated: a partial list of dependents is a prompt to go grep, which
// defeats the group's purpose, while the count alone still states the scale honestly.
//
// The value is a JUDGEMENT, and the honest reasoning is recorded here rather than implied.
// Two inputs. The retention ring's history says an impure list converts into acted-upon
// evidence when small and complete (it did at 14 rows) and dies when large and truncated.
// And the measured distribution over filament's 969 importable symbols: 765 have 1-5
// importers, 110 have 6-13, 48 have 14-24, 24 have 25-40, 14 have 41-84, 8 have 85+ - a
// continuous distribution with no natural gap to sit in.
//
// 24 is p95 of that distribution. It is set higher than the ring's 14 because a row here
// is a bare file path, roughly an order of magnitude cheaper per row than a ring row
// carrying carrier and chain enrichments, so the token argument for a tight cap is weaker.
//
// Disclosure, so a reader can judge the choice: the facade that motivated this group has
// 22 unreached importers, so this cap includes it and a p90 cap (13) would have suppressed
// it. The distribution came first, but the coincidence is real and worth stating.
const ImportersCap = 24

const (
	// InheritsDecay — type hierarchy is a strong structural signal.
	InheritsDecay = 0.7
	// ComposesDecay — field/association; ORM relationships survive 2 hops.
	ComposesDecay = 0.5
	// IncludesDecay — mixins/imports are weak, prune early.
	IncludesDecay = 0.3
	// StructuralMinConf — lowered floor for structural edges (composes/inherits/includes) so ORM chains survive 2 hops.
	StructuralMinConf = 0.2
	// TestsDecay — test edges are weaker than structural edges but stronger than includes.
	TestsDecay = 0.5
)

// kindDecay returns the confidence multiplier for an edge kind during
// BFS traversal. Per-kind values ensure ORM associations (composes)
// survive two hops while mixins/imports prune early.
func kindDecay(edgeKind string) float64 {
	switch edgeKind {
	case "inherits":
		return InheritsDecay
	case "composes":
		return ComposesDecay
	case "includes":
		return IncludesDecay
	case "tests":
		return TestsDecay
	default:
		return 1.0
	}
}

// CallerHop describes one indirect caller — a symbol reachable from
// the subject via more than one calls-edge step. Via is the caller
// one hop closer to the subject (predecessor on the BFS shortest
// path), so a consumer can render "X calls Y which calls <subject>".
// Hops is 1-indexed from the subject: Hops=2 means "callers of
// direct callers". ViaTemporal is true when this hop traversed a
// temporal coupling edge rather than a structural one.
type CallerHop struct {
	Symbol      model.Symbol
	Via         model.Symbol
	Hops        int
	ViaTemporal bool
}

// Result is the full blast-radius answer for one subject symbol. The
// shape is fixed by the pitch's public API.
//
// Risk is one of RiskLow / RiskMedium / RiskHigh. RiskReasons is
// guaranteed to have at least one entry so consumers can read
// `Reasons[0]` for the primary factor without a length check; the
// slice type leaves room for additional factors (e.g. "crosses
// module boundary") when the pitch's extension clause triggers.
// AffectedTests is populated only when Options.IncludeTests is set;
// the empty, non-nil default keeps JSON encoders stable.
// EdgeSite records the file and line of an edge for snippet generation.
type EdgeSite struct {
	FileID *int64
	Line   *int
}

type Result struct {
	Symbol          model.Symbol
	Risk            string
	RiskReasons     []string
	DirectCallers   []model.Symbol
	IndirectCallers []CallerHop
	AffectedTests   []string
	TotalAffected   int
	// BeyondMaxHops counts the callers one hop past MaxHops, where the walk
	// stopped. Zero for a walk that ran out of callers by itself.
	BeyondMaxHops int
	MaxHops       int
	// Capped says the walk reached more callers than MaxResults keeps: going
	// further would trade the callers listed for others.
	Capped bool
	// DirectTemporalIDs tracks which direct callers were reached via
	// a temporal edge. Keyed by symbol ID.
	DirectTemporalIDs map[int64]bool

	// DirectEdgeSites records the edge file/line for each direct caller,
	// keyed by symbol ID. Used for call-site snippet generation.
	DirectEdgeSites map[int64]EdgeSite

	// DirectConfidence records the cumulative path confidence for each
	// direct caller, keyed by symbol ID. This is the same score the
	// engine ranks by at the MaxResults cap boundary (capResults). Response
	// shapers use it to enumerate the highest-confidence subset inline when
	// the full direct list is capped: only enumerated callers carry
	// file:line and are citable, so the enumerated slice must be the most
	// relevant callers, not an arbitrary (ID-ordered) prefix.
	DirectConfidence map[int64]float64

	// DirectReferences marks the direct callers of a Swift, Java or Go subject that
	// name it without calling it: a weak property, a property read, a method
	// passed as a value, the entity of a repository. nil for other languages.
	DirectReferences map[int64]bool

	// DirectThroughInterface marks the direct callers that name an interface
	// method the subject implements, not the subject.
	DirectThroughInterface map[int64]bool

	// CallerFan records each capped caller's in-degree, keyed by symbol ID.
	// Populated only when the result cap engaged (nil otherwise): the same
	// tie-break capResults uses among equal-confidence callers, exported so
	// response shapers rank a fan-carrier (a caller worth pivoting to, e.g.
	// laravel's app() helper) above leaf callers within an enumeration cap.
	CallerFan map[int64]int

	EdgesTraversed    int
	SubjectHasCallees bool
	// ViewReached is true when a view template (ERB) reaches the subject via a
	// calls/references edge. Such edges have a NULL source_id (the source is a
	// template, not a symbol), so they never appear in DirectCallers — the BFS
	// only traverses symbol→symbol edges. ViewReached is the only place a
	// view-helper or Stimulus-dispatched symbol's view reachability surfaces.
	ViewReached bool

	// Edge-kind groups. A node appears in at most one group. Subclasses and
	// includes are filtered views over the capped DirectCallers/IndirectCallers,
	// bucketed by the edge kind that discovered each node first in BFS order.
	// AffectedViaComposition is computed independently from the edge table (the
	// complete reverse-composition set), so it may surface composers the result
	// cap evicted from the caller lists — that is the point on high-fan-out hubs.
	AffectedSubclasses     []model.Symbol
	AffectedViaComposition []model.Symbol
	AffectedViaIncludes    []model.Symbol

	// SymbolTiers classifies each affected symbol by relevance tier.
	// Keyed by symbol ID. Used by response shapers to cap output.
	SymbolTiers map[int64]Tier

	// RetainedViaInterfaces lists the interface-laundered may-retain holders
	// (see RetainedHolder): structs holding the subject only behind an
	// interface-typed field whose concrete satisfier carries the subject.
	// Computed one interface indirection deep from the carrier closure; a
	// weaker claim than the caller lists, so it never feeds TotalAffected.
	RetainedViaInterfaces []RetainedHolder
	// RetainedCount is the full computed holder count BEFORE the result cap,
	// so a capped RetainedViaInterfaces list is self-evident from
	// RetainedCount > len(RetainedViaInterfaces).
	RetainedCount int
	// RetainedPurity records the test-file satisfiers the ring refused to
	// launder through (see RetentionPurity), so the exclusion is auditable
	// instead of looking like an empty or short ring.
	RetainedPurity RetentionPurity
	// RetainedOffset echoes how many ring rows this response skipped, so a
	// page is self-locating: rows RetainedOffset+1 .. RetainedOffset+len of
	// RetainedCount.
	RetainedOffset int
	// RetainedFingerprint identifies the index generation the ring was cut
	// from (see indexFingerprint). Pages sharing it are unionable; a
	// mismatch means the index moved and the pages must not be merged.
	RetainedFingerprint string
	// RetainedViews is how many of the ring's rows are SwiftUI views held
	// through a concrete model, on any page.
	RetainedViews int

	// ImportersNotReached lists FILES that carry an inbound `imports` edge to the
	// subject and appear nowhere in the caller lists. On a Laravel facade this is the
	// real dependent set: the facade declares only getFacadeAccessor(), so a
	// `Foo::bar()` static call binds to no method symbol and produces no call edge,
	// leaving the `use` import as the only recorded evidence. Measured on filament's
	// FilamentAsset: 32 importers, 12 affected, 22 unreported, and 22 of 22 verified
	// to make a genuine static call.
	//
	// Like RetainedViaInterfaces this is a WEAKER claim than a call edge, so it never
	// feeds TotalAffected and never moves the completeness verdict. Adding these rows
	// to the radius was tried and measured: it tripled total_affected and flipped the
	// verdict to `partial`, which is the "Sense is unsure, re-grep everything" failure
	// this group exists to prevent.
	//
	// FILES, not symbols, and no synthetic line numbers: there is no call site to cite
	// (that is the whole reason the group exists), and PHP attributes an import to the
	// file's namespace symbol, so several importers share one symbol name.
	ImportersNotReached []string
	// ImportersNotReachedCount is the true number of such files even when the list is
	// SUPPRESSED for exceeding ImportersCap, so the count never lies about scale.
	ImportersNotReachedCount int

	Truncated bool
}

// Compute returns the blast radius of symbolIDs under the given
// options. The first ID is the canonical subject for display; all IDs
// seed the BFS frontier at hop 0. This handles Ruby class reopenings
// where a single class is defined across multiple files — callers may
// point to any reopening, so all must be seeds.
//
// For single-symbol queries, pass a one-element slice.
// TraversalKinds is the edge vocabulary the blast BFS follows. Declared rather than
// written inline so TestEdgeKindConsumerParity can assert it against
// model.AllEdgeKinds: `imports` was absent here for two months after the PHP extractor
// began emitting it, and a facade's real dependents went unreported as a result.
//
// EXEMPT: model.EdgeImports. An import means "this file names the symbol", which on a
// facade also means "calls it" but on an ordinary class adds nothing the call edges do
// not already carry. Traversing it was measured: total_affected 12 -> 45 and the verdict
// flipped to `partial`. Those importers surface as their own response group instead.
var TraversalKinds = []model.EdgeKind{
	model.EdgeCalls,
	model.EdgeComposes,
	model.EdgeIncludes,
	model.EdgeInherits,
	model.EdgeTemporal,
	model.EdgeTests,
	model.EdgeReferences,
}

func Compute(ctx context.Context, db *sql.DB, symbolIDs []int64, opts Options) (Result, error) {
	if len(symbolIDs) == 0 {
		return Result{}, fmt.Errorf("blast: no symbol IDs provided")
	}
	opts = opts.withDefaults()

	subject, err := loadSymbol(ctx, db, symbolIDs[0])
	if err != nil {
		return Result{}, fmt.Errorf("blast: load subject %d: %w", symbolIDs[0], err)
	}

	hasCallees := subjectHasCallees(ctx, db, symbolIDs)
	viewReached := subjectViewReached(ctx, db, symbolIDs)

	state, err := seedFrontier(ctx, db, subject, symbolIDs)
	if err != nil {
		return Result{}, err
	}

	if err := state.walk(ctx, db, opts); err != nil {
		return Result{}, err
	}

	// Split visited into caller-direct (hop ≤1, from edges) and indirect
	// (hop >1). Seeds and children are skipped from output — children seed
	// the BFS frontier so callers of methods are found, but they are not
	// part of the blast radius (they are the symbol's own members).
	seedSet := make(map[int64]struct{}, len(symbolIDs))
	for _, id := range symbolIDs {
		seedSet[id] = struct{}{}
	}
	directIDs, indirectIDs := state.partition(seedSet)
	directIDs = dropTestFileIDs(ctx, db, directIDs, opts.IncludeTests)
	indirectIDs = dropTestFileIDs(ctx, db, indirectIDs, opts.IncludeTests)
	totalAffectedCount := len(directIDs) + len(indirectIDs)
	// Snapshot the uncapped affected set so reverse-composition dependents the BFS
	// pruned by confidence (surfaced below from the edge table) can be reconciled
	// into total_affected rather than appearing only in the composition list.
	affectedSet := idSet(directIDs, indirectIDs)
	// Test-file flags feed the cap's production-first ranking. Fetched here —
	// only when the cap will actually bite — so capResults stays a pure sort
	// over maps and the common under-cap blast never pays the lookup.
	var testFlags map[int64]bool
	if totalAffectedCount > opts.MaxResults {
		allIDs := append(append(make([]int64, 0, totalAffectedCount), directIDs...), indirectIDs...)
		testFlags = testFileFlags(ctx, db, allIDs)
		state.fanIn = incomingEdgeCounts(ctx, db, allIDs)
	}
	directIDs, indirectIDs = state.capResults(directIDs, indirectIDs, testFlags, opts.MaxResults)

	symbolsByID, err := state.hydrate(ctx, db, subject, directIDs, indirectIDs)
	if err != nil {
		return Result{}, fmt.Errorf("blast: hydrate callers: %w", err)
	}

	isSelf := selfMethodPredicate(subject, seedSet)
	directCallers, directTemporalIDs, directEdgeSites, directConfidence, excludedD := state.buildDirectCallers(directIDs, symbolsByID, isSelf)
	indirectCallers, excludedI := state.buildIndirectCallers(indirectIDs, symbolsByID, isSelf)
	totalAffectedCount -= excludedD + excludedI

	affectedTests := []string{}
	if opts.IncludeTests {
		affectedTests, err = state.loadAffectedTests(ctx, db, subject, directIDs, indirectIDs)
		if err != nil {
			return Result{}, fmt.Errorf("blast: load tests: %w", err)
		}
	}

	risk, reasons := classifyRisk(state.countCallers(directCallers), hasTemporal(directTemporalIDs, indirectCallers))
	symbolTiers := state.buildTiers(directIDs, indirectIDs, symbolsByID, isSelf)
	subclasses, viaIncludes := state.buildEdgeKindGroups(directIDs, indirectIDs, symbolsByID, isSelf)

	viaComposition, retention, err := state.loadEdgeTableGroups(ctx, db, subject, symbolIDs, seedSet, subclasses, viaIncludes, isSelf, opts)
	if err != nil {
		return Result{}, err
	}
	// Count any composer the BFS did not visit (pruned by confidence) into the
	// total so total_affected never under-reports what the response surfaces.
	totalAffectedCount += countUnvisited(viaComposition, affectedSet)

	// The importer group is defined against what the traversal REACHED, so it is
	// computed here rather than inside the BFS.
	reached := make([]int64, 0, len(directIDs)+len(indirectIDs)+len(symbolIDs))
	reached = append(reached, directIDs...)
	reached = append(reached, indirectIDs...)
	reached = append(reached, symbolIDs...) // the subject's own file is not a dependent
	importerFiles, importerCount, err := importersNotReached(ctx, db, symbolIDs, reached)
	if err != nil {
		return Result{}, fmt.Errorf("blast: importers not reached: %w", err)
	}

	return Result{
		Symbol:                   subject,
		Risk:                     risk,
		RiskReasons:              reasons,
		DirectCallers:            directCallers,
		IndirectCallers:          indirectCallers,
		AffectedTests:            affectedTests,
		TotalAffected:            totalAffectedCount,
		BeyondMaxHops:            state.beyond,
		MaxHops:                  opts.MaxHops,
		Capped:                   totalAffectedCount > opts.MaxResults,
		EdgesTraversed:           state.edgesTraversed,
		SubjectHasCallees:        hasCallees,
		ViewReached:              viewReached,
		DirectTemporalIDs:        directTemporalIDs,
		DirectEdgeSites:          directEdgeSites,
		DirectConfidence:         directConfidence,
		DirectReferences:         state.onlyReferences(ctx, db, subject, symbolIDs, directIDs),
		DirectThroughInterface:   state.throughInterface(directIDs),
		CallerFan:                state.fanIn,
		AffectedSubclasses:       subclasses,
		AffectedViaComposition:   viaComposition,
		AffectedViaIncludes:      viaIncludes,
		RetainedViaInterfaces:    retention.holders,
		RetainedCount:            retention.count,
		RetainedPurity:           retention.purity,
		RetainedOffset:           retention.offset,
		RetainedFingerprint:      retention.fingerprint,
		RetainedViews:            retention.views,
		SymbolTiers:              symbolTiers,
		ImportersNotReached:      importerFiles,
		ImportersNotReachedCount: importerCount,
		Truncated:                state.truncated,
	}, nil
}

// importersNotReached returns the FILES holding an inbound `imports` edge to the
// subject that the traversal never reached, plus the true count before suppression.
//
// Exclusion is per FILE, not per symbol, and that distinction is the whole correctness
// of this function. PHP attributes an import to the file's NAMESPACE symbol, so the
// symbol an imports edge starts from is never the class symbol a call edge would find.
// Matching on symbol id therefore excludes nothing: measured on filament's FilamentAsset
// it reported all 32 importers instead of the 22 the caller lists had not already
// covered, i.e. it re-listed rows sitting in the answer.
//
// Runs AFTER the traversal because "reached" is defined by the caller lists. `imports` is
// emitted by the PHP extractor only, so every other language gets an empty group.
// Past ImportersCap the list is suppressed and only the count is returned.
func importersNotReached(ctx context.Context, db *sql.DB, symbolIDs []int64, reached []int64) ([]string, int, error) {
	if len(symbolIDs) == 0 {
		return nil, 0, nil
	}
	reachedFiles, err := fileIDsOf(ctx, db, reached)
	if err != nil {
		return nil, 0, err
	}

	placeholders := strings.Repeat("?,", len(symbolIDs))
	placeholders = placeholders[:len(placeholders)-1]
	q := `SELECT DISTINCT s.file_id, f.path
	      FROM sense_edges e
	      JOIN sense_symbols s ON s.id = e.source_id
	      JOIN sense_files f ON f.id = s.file_id
	      WHERE e.target_id IN (` + placeholders + `)
	        AND e.kind = 'imports'
	        AND e.source_id IS NOT NULL
	      ORDER BY f.path`
	args := make([]any, 0, len(symbolIDs))
	for _, id := range symbolIDs {
		args = append(args, id)
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	var files []string
	for rows.Next() {
		var fileID int64
		var path string
		if err := rows.Scan(&fileID, &path); err != nil {
			return nil, 0, err
		}
		if _, ok := reachedFiles[fileID]; ok {
			continue // a call edge already put this file in the answer
		}
		files = append(files, path)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	count := len(files)
	if count > ImportersCap {
		return nil, count, nil
	}
	return files, count, nil
}

// fileIDsOf resolves symbol ids to the set of files they live in, chunked to stay under
// SQLite's SQLITE_MAX_VARIABLE_NUMBER like expandFrontier does.
func fileIDsOf(ctx context.Context, db *sql.DB, symbolIDs []int64) (map[int64]struct{}, error) {
	out := make(map[int64]struct{}, len(symbolIDs))
	const chunk = 500
	for start := 0; start < len(symbolIDs); start += chunk {
		end := start + chunk
		if end > len(symbolIDs) {
			end = len(symbolIDs)
		}
		batch := symbolIDs[start:end]
		placeholders := strings.Repeat("?,", len(batch))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, 0, len(batch))
		for _, id := range batch {
			args = append(args, id)
		}
		rows, err := db.QueryContext(ctx,
			`SELECT DISTINCT file_id FROM sense_symbols WHERE id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var fid int64
			if err := rows.Scan(&fid); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[fid] = struct{}{}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

// loadEdgeTableGroups computes the two edge-table-derived groups after the
// BFS: reverse composition and the retention closure.
//
// Composition is derived from the edge table directly rather than from the
// capped/visitedKind-bucketed callers: on a high-fan-out hub the reverse
// composers (e.g. every Django model holding a ForeignKey to this one) ride
// low-confidence composes edges that capResults evicts beneath the 1.0
// call/test callers, and a composer that also calls the subject is recorded
// under the calls edge and never bucketed here. excludeGrouped keeps the
// one-node-one-group invariant against the inherits/includes buckets. The
// composer IDs are fetched once and shared: the composition group and the
// retention closure's fixpoint level 1 read the same reverse-composes set.
func (s *bfsState) loadEdgeTableGroups(ctx context.Context, db *sql.DB, subject model.Symbol, symbolIDs []int64, seedSet map[int64]struct{}, subclasses, viaIncludes []model.Symbol, isSelf selfMethodFn, opts Options) ([]model.Symbol, retentionOutcome, error) {
	excludeGrouped := symbolIDSet(subclasses, viaIncludes)
	composerIDs, err := inboundComposers(ctx, db, symbolIDs)
	if err != nil {
		return nil, retentionOutcome{}, fmt.Errorf("blast: reverse composition: %w", err)
	}
	// Only the composition group drops test-file composers; retention is left
	// on the full composer set and keeps its own test-file satisfier rule.
	viaComposition, err := s.loadReverseComposition(ctx, db, dropTestFileIDs(ctx, db, composerIDs, opts.IncludeTests), seedSet, excludeGrouped, isSelf, opts.MaxResults)
	if err != nil {
		return nil, retentionOutcome{}, fmt.Errorf("blast: reverse composition: %w", err)
	}
	retention, err := loadRetention(ctx, db, subject, symbolIDs, composerIDs, s.childSet, excludeGrouped, isSelf,
		retentionPage{offset: opts.RetainedOffset, limit: opts.MaxResults})
	if err != nil {
		return nil, retentionOutcome{}, fmt.Errorf("blast: retention closure: %w", err)
	}
	if retention.truncated {
		s.truncated = true
	}
	return viaComposition, retention, nil
}

// bfsState carries the mutable traversal state of one blast computation: the
// visited hop-distance map and the per-node path metadata the BFS records
// (predecessor, edge kind, cumulative confidence, edge site, and whether the
// node was reached only via a temporal edge), the type's own members that seed
// the frontier but are excluded from output, the current frontier, and the
// running edge/truncation counters.
type bfsState struct {
	visited     map[int64]int
	predecessor map[int64]int64
	viaTemporal map[int64]bool
	visitedKind map[int64]string
	pathConf    map[int64]float64
	edgeSites   map[int64]EdgeSite
	frontier    []int64
	childSet    map[int64]struct{}
	// crossed holds the interface and parent-class methods the walk went
	// through.
	crossed map[int64]struct{}
	// overrides holds the overrides that led the walk to a parent class's
	// method at the current hop.
	overrides []sqlite.Override
	// viaInterface marks what walkThroughInterfaces added. Those callers may
	// run the subject; the ones the plain walk found do.
	viaInterface map[int64]bool
	// leftOut marks the methods some of whose calls were left out.
	leftOut map[int64]bool
	// fanIn holds per-caller in-degree, populated only when the result cap
	// bites (see Compute); capResults reads a nil map as all-zero.
	fanIn          map[int64]int
	truncated      bool
	edgesTraversed int
	// beyond counts the callers the hop limit kept the walk from.
	beyond int
}

// withDefaults fills the zero-value option fields with their defaults: MaxHops
// 0 ⇒ three hops, MinConfidence 0 ⇒ 0.5, MaxResults 0 ⇒ 100.
func (o Options) withDefaults() Options {
	if o.MaxHops <= 0 {
		o.MaxHops = defaultMaxHops
	}
	if o.MinConfidence <= 0 {
		o.MinConfidence = defaultMinConfidence
	}
	if o.MaxResults <= 0 {
		o.MaxResults = defaultMaxResults
	}
	return o
}

// seedFrontier builds the initial BFS state: the subject IDs seed the frontier
// at hop 0, and for concrete types the type's own methods are added as members
// (so callers of methods are discoverable) tracked in childSet so they can be
// excluded from the radius output.
func seedFrontier(ctx context.Context, db *sql.DB, subject model.Symbol, symbolIDs []int64) (*bfsState, error) {
	s := &bfsState{
		visited:     map[int64]int{},
		predecessor: map[int64]int64{},
		viaTemporal: map[int64]bool{},
		visitedKind: map[int64]string{},
		pathConf:    map[int64]float64{},
		edgeSites:   map[int64]EdgeSite{},
		frontier:    make([]int64, 0, len(symbolIDs)),
		childSet:    map[int64]struct{}{},
		crossed:     map[int64]struct{}{},

		viaInterface: map[int64]bool{},
		leftOut:      map[int64]bool{},
	}
	for _, id := range symbolIDs {
		s.visited[id] = 0
		s.pathConf[id] = 1.0
		s.frontier = append(s.frontier, id)
	}

	if shouldExpandChildren(subject.Kind) {
		childIDs, err := loadChildIDs(ctx, db, symbolIDs)
		if err != nil {
			return nil, fmt.Errorf("blast: load children: %w", err)
		}
		s.addHiddenSeeds(childIDs, 1.0)
	}
	if subject.Kind == model.KindMethod {
		pairs, err := InterfaceMethods(ctx, db, symbolIDs)
		if err != nil {
			return nil, fmt.Errorf("blast: load interface methods: %w", err)
		}
		ifaceIDs := make([]int64, 0, len(pairs))
		for _, p := range pairs {
			if p.direct {
				ifaceIDs = append(ifaceIDs, p.Iface)
				s.crossed[p.Iface] = struct{}{}
				s.overrides = append(s.overrides, sqlite.Override{Method: p.Impl, Parent: p.Iface})
			}
		}
		s.addHiddenSeeds(ifaceIDs, dispatchConfidence)
	}
	return s, nil
}

// dispatchConfidence is the path confidence a caller reached through an
// interface or trait method starts from: the call names the interface, and
// the concrete method is one of the implementations it may run. It matches
// the confidence sense_graph gives dispatch_inferred callers.
const dispatchConfidence = 0.8

// addHiddenSeeds puts symbols on the frontier at hop 0 without making them
// part of the blast radius: a type's own members, and the interface or trait
// methods a concrete method implements. Both are the subject seen another
// way; their callers are what the change reaches.
func (s *bfsState) addHiddenSeeds(ids []int64, conf float64) {
	for _, id := range ids {
		if _, seen := s.visited[id]; seen {
			continue
		}
		s.visited[id] = 0
		s.pathConf[id] = conf
		s.visitedKind[id] = "member"
		s.frontier = append(s.frontier, id)
		s.childSet[id] = struct{}{}
	}
}

// expandOneHop advances the BFS by one hop: it expands the current frontier,
// groups qualifying in-edges per source, admits each source via its chosen
// path (the temporal-sink decision lives in chooseHopCand), caps the frontier
// width, and replaces the frontier with the surviving structural expansions.
func (s *bfsState) expandOneHop(ctx context.Context, db *sql.DB, hop int, opts Options) error {
	pairs, err := expandFrontier(ctx, db, s.frontier)
	if err != nil {
		return fmt.Errorf("blast: hop %d: %w", hop, err)
	}
	if pairs, err = s.dropInheritedCalls(ctx, db, pairs); err != nil {
		return fmt.Errorf("blast: hop %d: load inherited calls: %w", hop, err)
	}
	s.edgesTraversed += len(pairs)

	bySource, order := s.groupBySource(pairs, opts)
	next := s.admitSources(order, bySource, hop)
	s.frontier = s.capFrontier(ctx, db, next)
	return nil
}

// dropInheritedCalls leaves out the calls to an interface's or a parent class's
// method that run none of the overrides the walk came from.
func (s *bfsState) dropInheritedCalls(ctx context.Context, db *sql.DB, pairs []edgePair) ([]edgePair, error) {
	inherited, err := sqlite.InheritedCalls(ctx, db, s.overrides)
	s.overrides = nil
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(pairs, func(p edgePair) bool {
		_, drop := inherited[sqlite.InheritedCall{Caller: p.source, Parent: p.target}]
		if drop = drop && p.kind == string(model.EdgeCalls); drop {
			s.leftOut[p.target] = true
		}
		return drop
	}), nil
}

// walk runs the traversal from the seeds: the plain walk over the edges, then
// the callers that only an interface leads to.
func (s *bfsState) walk(ctx context.Context, db *sql.DB, opts Options) error {
	for hop := 1; hop <= opts.MaxHops; hop++ {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("blast: cancelled at hop %d: %w", hop, err)
		}
		if err := s.expandOneHop(ctx, db, hop, opts); err != nil {
			return err
		}
		if len(s.frontier) == 0 {
			break
		}
	}
	err := s.walkThroughInterfaces(ctx, db, opts, false)
	if err == nil && !s.reachedProduction(ctx, db) {
		err = s.walkThroughInterfaces(ctx, db, opts, true)
	}
	if err != nil {
		return err
	}
	return s.countBeyond(ctx, db, opts)
}

// countBeyond counts the callers of what the walk reached at its last hop:
// the ones the hop limit kept it from.
func (s *bfsState) countBeyond(ctx context.Context, db *sql.DB, opts Options) error {
	var last []int64
	for id, at := range s.visited {
		// The walk never goes on from what a test or a co-change led to.
		if kind := s.visitedKind[id]; at == opts.MaxHops && kind != "temporal" && kind != "tests" {
			last = append(last, id)
		}
	}
	if len(last) == 0 {
		return nil
	}
	slices.Sort(last)
	pairs, err := expandFrontier(ctx, db, last)
	if err != nil {
		return fmt.Errorf("blast: past hop %d: %w", opts.MaxHops, err)
	}
	_, order := s.groupBySource(pairs, opts)
	s.beyond = len(dropTestFileIDs(ctx, db, order, opts.IncludeTests))
	return nil
}

// reachedProduction reports whether the walk found anything outside tests.
func (s *bfsState) reachedProduction(ctx context.Context, db *sql.DB) bool {
	var found []int64
	for id, hop := range s.visited {
		if hop > 0 {
			found = append(found, id)
		}
	}
	return len(dropTestFileIDs(ctx, db, found, false)) > 0
}

// walkThroughInterfaces goes on from what the walk reached to the callers that
// only name an interface or a parent class: a service calling the next one
// through its interface is how a layered application is wired, and a base class
// calls the methods its children override. It starts from the subject's own
// methods, runs after the plain walk and adds to it. Crossing on the way would
// let a short, less certain route claim a symbol before its plain one, and what
// lies behind it could then fall under the confidence floor. It leaves out wide
// interface methods. Only when that leaves nothing to answer does the subject
// cross them too: "0 affected" would be read as safe to change.
func (s *bfsState) walkThroughInterfaces(ctx context.Context, db *sql.DB, opts Options, wide bool) error {
	s.frontier = nil
	for hop := 0; hop < opts.MaxHops; hop++ {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("blast: cancelled at interface hop %d: %w", hop, err)
		}
		crossed, err := s.crossInterfaces(ctx, db, hop, opts, wide && hop == 0)
		if err != nil {
			return fmt.Errorf("blast: hop %d: load interface methods: %w", hop, err)
		}
		s.frontier = s.capFrontier(ctx, db, append(s.frontier, crossed...))
		if err := s.expandOneHop(ctx, db, hop+1, opts); err != nil {
			return err
		}
	}
	return nil
}

// crossInterfaces returns the interface methods that the methods reached at
// hop implement, and the parent-class methods they override. Each is the reached method seen another way, so it is walked
// but never listed, at dispatchConfidence of the path that led to it.
func (s *bfsState) crossInterfaces(ctx context.Context, db *sql.DB, hop int, opts Options, wide bool) ([]int64, error) {
	var reached []int64
	for id, at := range s.visited {
		if at == hop && !s.viaTemporal[id] {
			reached = append(reached, id)
		}
	}
	slices.Sort(reached)
	pairs, err := InterfaceMethods(ctx, db, reached)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(pairs, func(i, j int) bool { return s.pathConf[pairs[i].Impl] > s.pathConf[pairs[j].Impl] })
	var out []int64
	for _, p := range pairs {
		conf := s.pathConf[p.Impl] * dispatchConfidence
		_, crossed := s.crossed[p.Iface]
		if _, seen := s.visited[p.Iface]; seen && !crossed || (p.Wide && !wide) || conf < opts.MinConfidence {
			continue
		}
		// One that is affected itself is not crossed at all. One that several
		// overrides lead to is crossed once, and again for a later override when
		// calls that did not run the earlier ones were left out.
		s.overrides = append(s.overrides, sqlite.Override{Method: p.Impl, Parent: p.Iface})
		if crossed {
			if s.leftOut[p.Iface] {
				delete(s.leftOut, p.Iface)
				out = append(out, p.Iface)
			}
			continue
		}
		s.visited[p.Iface] = hop
		s.pathConf[p.Iface] = conf
		s.predecessor[p.Iface] = p.Impl
		s.crossed[p.Iface] = struct{}{}
		s.viaInterface[p.Iface] = true
		out = append(out, p.Iface)
	}
	return out, nil
}

// groupBySource collects this hop's qualifying in-edges by source node, so the
// expand-vs-sink and predecessor decisions are made per-node rather than
// per-edge in iteration order. An edge qualifies when its source is unvisited
// and the cumulative path confidence clears the threshold (a lower structural
// floor lets ORM chains survive two hops). order preserves first-seen source
// order for deterministic output.
func (s *bfsState) groupBySource(pairs []edgePair, opts Options) (map[int64][]hopCand, []int64) {
	bySource := map[int64][]hopCand{}
	var order []int64
	for _, pair := range pairs {
		if _, seen := s.visited[pair.source]; seen {
			continue
		}
		cumConf := s.pathConf[pair.target] * pair.confidence * kindDecay(pair.kind)
		minConf := opts.MinConfidence
		if pair.kind == "composes" || pair.kind == "inherits" || pair.kind == "includes" {
			minConf = StructuralMinConf
		}
		if cumConf < minConf {
			continue
		}
		if _, ok := bySource[pair.source]; !ok {
			order = append(order, pair.source)
		}
		bySource[pair.source] = append(bySource[pair.source], hopCand{
			target:  pair.target,
			kind:    pair.kind,
			cumConf: cumConf,
			fileID:  pair.fileID,
			line:    pair.line,
		})
	}
	return bySource, order
}

// chooseHopCand picks the edge a node is recorded as reached by, and reports
// whether the node expands. An edge written in the code is preferred, then a
// `tests` edge, then a temporal one, and among equals the highest cumulative
// confidence. A node reached this hop ONLY by the last two is a sink, recorded
// but never expanded: git co-change does not launder into a transitive
// structural path, and what extends or calls the test of a symbol does not
// depend on the symbol.
func chooseHopCand(cands []hopCand) (chosen hopCand, expands bool) {
	chosen = cands[0]
	for _, c := range cands[1:] {
		was, is := evidence(chosen.kind), evidence(c.kind)
		if is > was || is == was && c.cumConf > chosen.cumConf {
			chosen = c
		}
	}
	return chosen, chosen.kind != "tests" && chosen.kind != "temporal"
}

// evidence ranks an edge kind: written in the code, pairing a test with its
// subject, or found in the git history.
func evidence(kind string) int {
	switch kind {
	case "temporal":
		return 0
	case "tests":
		return 1
	}
	return 2
}

// admitSources records each grouped source at this hop via its chosen path and
// returns the nodes that expand next. A sink (see chooseHopCand) is recorded but
// not returned.
func (s *bfsState) admitSources(order []int64, bySource map[int64][]hopCand, hop int) []int64 {
	var next []int64
	for _, src := range order {
		chosen, expands := chooseHopCand(bySource[src])
		s.visited[src] = hop
		s.predecessor[src] = chosen.target
		s.visitedKind[src] = chosen.kind
		s.pathConf[src] = chosen.cumConf
		s.edgeSites[src] = EdgeSite{FileID: chosen.fileID, Line: chosen.line}
		if s.viaInterface[chosen.target] {
			s.viaInterface[src] = true
		}
		if chosen.kind == "temporal" {
			s.viaTemporal[src] = true
		}
		if expands {
			next = append(next, src)
		}
	}
	return next
}

// capFrontier caps the next frontier to MaxFrontierWidth: keep the highest
// path confidence; among the equal-confidence band straddling the cut, keep
// the nodes most likely to carry undiscovered callers (highest in-degree);
// among those, lowest symbol ID for determinism. Evicting a node deletes its
// entire unexplored subtree from the radius (laravel Container/app(): the
// app() helper carried a 110-caller fan, all silently dropped by a
// confidence-only tie), so in-degree, an upper bound on what the eviction
// discards next hop, is the tie-break. Evicted nodes are removed from
// visited so they may be re-discovered via a stronger path in a later hop.
// It records truncation when eviction happens.
func (s *bfsState) capFrontier(ctx context.Context, db *sql.DB, next []int64) []int64 {
	if len(next) <= MaxFrontierWidth {
		return next
	}
	sort.Slice(next, func(i, j int) bool {
		if s.pathConf[next[i]] != s.pathConf[next[j]] {
			return s.pathConf[next[i]] > s.pathConf[next[j]]
		}
		return next[i] < next[j]
	})
	s.rankTieBand(ctx, db, next)
	evicted := next[MaxFrontierWidth:]
	next = next[:MaxFrontierWidth]
	for _, id := range evicted {
		delete(s.visited, id)
		delete(s.predecessor, id)
		delete(s.visitedKind, id)
		delete(s.pathConf, id)
		delete(s.viaTemporal, id)
		delete(s.crossed, id)
		delete(s.viaInterface, id)
	}
	s.truncated = true
	return next
}

// rankTieBand reorders the equal-confidence run straddling the frontier cap
// cut by in-degree (then ID), so the cap keeps fan-carriers. Only that band is
// re-ranked: nodes above it survive regardless, nodes below are evicted
// regardless, so the in-degree lookup is paid only for the contested slice and
// only when the cap bites. A nil count map (query failure) leaves the
// confidence+ID order, the same degradation contract as testFileFlags.
func (s *bfsState) rankTieBand(ctx context.Context, db *sql.DB, next []int64) {
	cut := s.pathConf[next[MaxFrontierWidth-1]]
	lo := sort.Search(len(next), func(i int) bool { return s.pathConf[next[i]] <= cut })
	hi := sort.Search(len(next), func(i int) bool { return s.pathConf[next[i]] < cut })
	if hi <= MaxFrontierWidth {
		return
	}
	band := next[lo:hi]
	fan := incomingEdgeCounts(ctx, db, band)
	if fan == nil {
		return
	}
	sort.Slice(band, func(i, j int) bool {
		if fan[band[i]] != fan[band[j]] {
			return fan[band[i]] > fan[band[j]]
		}
		return band[i] < band[j]
	})
}

// partition splits the visited set into direct callers (hop ≤1) and indirect
// callers (hop >1). Seeds and the subject's own members are skipped: members
// seed the frontier so callers of methods are found, but they are not part of
// the blast radius.
func (s *bfsState) partition(seedSet map[int64]struct{}) (direct, indirect []int64) {
	for id, hops := range s.visited {
		if _, isSeed := seedSet[id]; isSeed {
			continue
		}
		if _, isChild := s.childSet[id]; isChild {
			continue
		}
		if _, isCrossed := s.crossed[id]; isCrossed {
			continue
		}
		if hops <= 1 {
			direct = append(direct, id)
		} else {
			indirect = append(indirect, id)
		}
	}
	return direct, indirect
}

// dropTestFileIDs removes symbols that live in test files when tests are not
// wanted. Callers and composers pass through it before anything counts or
// caps them, so total_affected, direct_callers_by_area and the enumeration
// all agree. Test callers were otherwise served as direct callers (django
// QuerySet: 32 of 60 rows).
func dropTestFileIDs(ctx context.Context, db *sql.DB, ids []int64, includeTests bool) []int64 {
	if includeTests {
		return ids
	}
	flags := testFileFlags(ctx, db, ids)
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if !flags[id] {
			out = append(out, id)
		}
	}
	return out
}

// capResults trims the caller sets to maxResults total, keeping production
// callers first and the highest-confidence callers within each group.
// testFlags marks callers living in test files (see testFileFlags); a nil map
// treats every caller as production, degrading to the confidence-only order.
func (s *bfsState) capResults(directIDs, indirectIDs []int64, testFlags map[int64]bool, maxResults int) ([]int64, []int64) {
	callerCount := len(directIDs) + len(indirectIDs)
	if callerCount <= maxResults {
		return directIDs, indirectIDs
	}
	type ranked struct {
		id     int64
		test   bool
		iface  bool
		conf   float64
		direct bool
	}
	all := make([]ranked, 0, callerCount)
	for _, id := range directIDs {
		all = append(all, ranked{id: id, test: testFlags[id], iface: s.viaInterface[id], conf: s.pathConf[id], direct: true})
	}
	for _, id := range indirectIDs {
		all = append(all, ranked{id: id, test: testFlags[id], iface: s.viaInterface[id], conf: s.pathConf[id], direct: false})
	}
	// Rank production callers over test-file callers, then what the plain walk
	// reached over what only an interface leads to, then by confidence, then
	// prefer direct callers, then break ties on symbol ID. Each key
	// matters on high-fan-out hubs where the cap cutoff lands among ties:
	//   - production-over-test keeps the impact audit's real dependents — a
	//     test fixture constructing the subject rides a 1.0 call edge and
	//     would otherwise evict every 0.9 production dependent (netbox
	//     Device: 49 setUpTestData callers vs the scattered cross-app ones);
	//   - direct-over-indirect keeps the "what breaks?" signal — a direct
	//     caller must not be evicted to make room for a weaker indirect one;
	//   - fan-carriers over leaves among remaining ties: a caller that itself
	//     has callers is the one worth surfacing on a hub anchor, because the
	//     agent can pivot to its fan (laravel Container: the app() helper and
	//     its 110 callers could never appear among 449 equal-confidence
	//     production direct callers under an ID-only tie-break);
	//   - the ID tie-break makes the kept set deterministic, so repeated
	//     blasts of the same symbol return the same callers (without it an
	//     unstable sort keeps an arbitrary subset that varies run to run and
	//     "audit every dependent" is unreproducible).
	sort.Slice(all, func(i, j int) bool {
		if all[i].test != all[j].test {
			return !all[i].test
		}
		if all[i].iface != all[j].iface {
			return !all[i].iface
		}
		if all[i].conf != all[j].conf {
			return all[i].conf > all[j].conf
		}
		if all[i].direct != all[j].direct {
			return all[i].direct
		}
		if s.fanIn[all[i].id] != s.fanIn[all[j].id] {
			return s.fanIn[all[i].id] > s.fanIn[all[j].id]
		}
		return all[i].id < all[j].id
	})
	all = all[:maxResults]

	kept := make(map[int64]struct{}, maxResults)
	for _, r := range all {
		kept[r.id] = struct{}{}
	}
	return filterIDs(directIDs, kept), filterIDs(indirectIDs, kept)
}

// hydrate bulk-reads the caller symbols, and the step below each indirect one
// for its CallerHop.Via, then pins the subject into the map. That step may be in
// neither list: an interface method the walk crossed, or a caller the result cap
// cut.
func (s *bfsState) hydrate(ctx context.Context, db *sql.DB, subject model.Symbol, directIDs, indirectIDs []int64) (map[int64]model.Symbol, error) {
	allIDs := slices.Concat(directIDs, indirectIDs)
	for _, id := range indirectIDs {
		allIDs = append(allIDs, s.predecessor[id])
	}
	symbolsByID, err := loadSymbols(ctx, db, allIDs)
	if err != nil {
		return nil, err
	}
	symbolsByID[subject.ID] = subject
	return symbolsByID, nil
}

// selfMethodFn reports whether a symbol is a member of the subject itself
// (excluded from the radius when the subject is a module or interface).
type selfMethodFn func(model.Symbol) bool

// selfMethodPredicate returns a predicate that, for a module/interface subject,
// reports whether a symbol is one of the subject's own members. For other
// subject kinds it always returns false (nothing is excluded as self).
func selfMethodPredicate(subject model.Symbol, seedSet map[int64]struct{}) selfMethodFn {
	excludeSelf := subject.Kind == model.KindModule || subject.Kind == model.KindInterface
	return func(sym model.Symbol) bool {
		if !excludeSelf {
			return false
		}
		if sym.ParentID == nil {
			return false
		}
		_, isSeed := seedSet[*sym.ParentID]
		return isSeed
	}
}

// buildDirectCallers hydrates the direct-caller IDs into symbols (skipping the
// subject's own members), recording which were reached via a temporal edge,
// each one's edge site, and its cumulative path confidence. Returns the
// callers, the temporal-ID set, the edge-site map, the confidence map, and the
// count excluded as self-members.
func (s *bfsState) buildDirectCallers(directIDs []int64, symbolsByID map[int64]model.Symbol, isSelf selfMethodFn) ([]model.Symbol, map[int64]bool, map[int64]EdgeSite, map[int64]float64, int) {
	excluded := 0
	callers := make([]model.Symbol, 0, len(directIDs))
	temporalIDs := map[int64]bool{}
	edgeSites := make(map[int64]EdgeSite, len(directIDs))
	confidence := make(map[int64]float64, len(directIDs))
	for _, id := range directIDs {
		sym, ok := symbolsByID[id]
		if !ok {
			continue
		}
		if isSelf(sym) {
			excluded++
			continue
		}
		callers = append(callers, sym)
		if s.viaTemporal[id] {
			temporalIDs[id] = true
		}
		if es, ok := s.edgeSites[id]; ok {
			edgeSites[id] = es
		}
		confidence[id] = s.pathConf[id]
	}
	sortSymbolsByID(callers)
	return callers, temporalIDs, edgeSites, confidence, excluded
}

// throughInterface returns the direct callers reached from an interface method.
func (s *bfsState) throughInterface(directIDs []int64) map[int64]bool {
	through := map[int64]bool{}
	for _, id := range directIDs {
		if _, ok := s.crossed[s.predecessor[id]]; ok {
			through[id] = true
		}
	}
	return through
}

// buildIndirectCallers hydrates the indirect-caller IDs into CallerHops
// (skipping self-members), attaching each hop's predecessor, hop distance, and
// temporal flag. Returns the hops and the count excluded as self-members.
func (s *bfsState) buildIndirectCallers(indirectIDs []int64, symbolsByID map[int64]model.Symbol, isSelf selfMethodFn) ([]CallerHop, int) {
	excluded := 0
	callers := make([]CallerHop, 0, len(indirectIDs))
	for _, id := range indirectIDs {
		sym, ok := symbolsByID[id]
		if !ok {
			continue
		}
		if isSelf(sym) {
			excluded++
			continue
		}
		via := symbolsByID[s.predecessor[id]]
		callers = append(callers, CallerHop{
			Symbol:      sym,
			Via:         via,
			Hops:        s.visited[id],
			ViaTemporal: s.viaTemporal[id],
		})
	}
	sortHopsByID(callers)
	return callers, excluded
}

// loadAffectedTests collects the test files targeting the subject, its members,
// and the affected callers. Members are included so tests directly targeting
// the subject's methods surface even though members are excluded from output.
func (s *bfsState) loadAffectedTests(ctx context.Context, db *sql.DB, subject model.Symbol, directIDs, indirectIDs []int64) ([]string, error) {
	testIDs := make([]int64, 0, 1+len(s.childSet)+len(directIDs)+len(indirectIDs))
	testIDs = append(testIDs, subject.ID)
	for id := range s.childSet {
		testIDs = append(testIDs, id)
	}
	testIDs = append(testIDs, directIDs...)
	testIDs = append(testIDs, indirectIDs...)
	return loadTestsTargeting(ctx, db, testIDs)
}

// countCallers counts the direct callers that risk is judged by. A `tests` edge
// is no call: having a test makes a change no riskier.
func (s *bfsState) countCallers(directCallers []model.Symbol) int {
	n := 0
	for _, c := range directCallers {
		if s.visitedKind[c.ID] != string(model.EdgeTests) {
			n++
		}
	}
	return n
}

// hasTemporal reports whether any affected caller — direct or indirect — was
// reached via a temporal (git co-change) edge, the signal that bumps risk.
func hasTemporal(directTemporalIDs map[int64]bool, indirectCallers []CallerHop) bool {
	if len(directTemporalIDs) > 0 {
		return true
	}
	for _, hop := range indirectCallers {
		if hop.ViaTemporal {
			return true
		}
	}
	return false
}

// buildTiers classifies each affected caller (skipping self-members) into its
// relevance tier, keyed by symbol ID.
func (s *bfsState) buildTiers(directIDs, indirectIDs []int64, symbolsByID map[int64]model.Symbol, isSelf selfMethodFn) map[int64]Tier {
	tiers := make(map[int64]Tier, len(directIDs)+len(indirectIDs))
	for _, ids := range [2][]int64{directIDs, indirectIDs} {
		for _, id := range ids {
			if sym, ok := symbolsByID[id]; ok && !isSelf(sym) {
				tiers[id] = classifyTier(s.visitedKind[id])
			}
		}
	}
	return tiers
}

// idSet collects two id slices into a membership set.
func idSet(a, b []int64) map[int64]struct{} {
	set := make(map[int64]struct{}, len(a)+len(b))
	for _, id := range a {
		set[id] = struct{}{}
	}
	for _, id := range b {
		set[id] = struct{}{}
	}
	return set
}

// symbolIDSet collects the ids of two symbol slices into a membership set.
func symbolIDSet(a, b []model.Symbol) map[int64]struct{} {
	set := make(map[int64]struct{}, len(a)+len(b))
	for _, sym := range a {
		set[sym.ID] = struct{}{}
	}
	for _, sym := range b {
		set[sym.ID] = struct{}{}
	}
	return set
}

// countUnvisited returns how many of syms are absent from visited — the
// composers the BFS pruned by confidence but the edge-table query still surfaced.
func countUnvisited(syms []model.Symbol, visited map[int64]struct{}) int {
	n := 0
	for _, sym := range syms {
		if _, seen := visited[sym.ID]; !seen {
			n++
		}
	}
	return n
}

// buildEdgeKindGroups partitions the affected callers (skipping self-members)
// into the structural edge-kind views — subclasses (inherits) and includes — by
// the edge kind that first discovered each node. Composition is NOT derived here:
// the visitedKind bucketing under-reports it (a composer also reached by a
// higher-confidence calls edge is recorded as a caller, and low-confidence
// composers are evicted by the result cap), so it is computed separately from
// the edge table — see loadReverseComposition.
func (s *bfsState) buildEdgeKindGroups(directIDs, indirectIDs []int64, symbolsByID map[int64]model.Symbol, isSelf selfMethodFn) (subclasses, viaIncludes []model.Symbol) {
	for _, idSlice := range [2][]int64{directIDs, indirectIDs} {
		for _, id := range idSlice {
			sym, ok := symbolsByID[id]
			if !ok || isSelf(sym) {
				continue
			}
			switch s.visitedKind[id] {
			case "inherits":
				subclasses = append(subclasses, sym)
			case "includes":
				viaIncludes = append(viaIncludes, sym)
			}
		}
	}
	return subclasses, viaIncludes
}

// edgePair is the (source, target) shape one BFS hop returns. source
// is the caller we're learning about; target is the node we already
// visited and are expanding from.
type edgePair struct {
	source     int64
	target     int64
	kind       string
	confidence float64
	fileID     *int64
	line       *int
}

// hopCand is a qualifying in-edge to one node within a single BFS hop,
// carrying the cumulative path confidence (not the raw edge confidence) so
// the per-node expand-vs-sink decision can pick the strongest route.
type hopCand struct {
	target  int64
	kind    string
	cumConf float64
	fileID  *int64
	line    *int
}

func subjectHasCallees(ctx context.Context, db *sql.DB, symbolIDs []int64) bool {
	placeholders := strings.Repeat("?,", len(symbolIDs))
	placeholders = placeholders[:len(placeholders)-1]
	q := `SELECT 1 FROM sense_edges WHERE source_id IN (` + placeholders + `) AND kind = 'calls' LIMIT 1`
	args := make([]any, len(symbolIDs))
	for i, id := range symbolIDs {
		args[i] = id
	}
	var one int
	return db.QueryRowContext(ctx, q, args...).Scan(&one) == nil
}

// subjectViewReached reports whether a view template (ERB) reaches any of the
// subject symbols via a calls/references edge. These edges carry a NULL
// source_id, so they are invisible to the symbol→symbol BFS; this direct
// edge-table check is the only way the subject's view reachability surfaces.
func subjectViewReached(ctx context.Context, db *sql.DB, symbolIDs []int64) bool {
	placeholders := strings.Repeat("?,", len(symbolIDs))
	placeholders = placeholders[:len(placeholders)-1]
	q := `SELECT 1 FROM sense_edges e
		JOIN sense_files f ON e.file_id = f.id
		WHERE e.target_id IN (` + placeholders + `)
		AND e.kind IN ('calls', 'references')
		AND f.path LIKE '%.erb' LIMIT 1`
	args := make([]any, len(symbolIDs))
	for i, id := range symbolIDs {
		args[i] = id
	}
	var one int
	return db.QueryRowContext(ctx, q, args...).Scan(&one) == nil
}

// expandFrontier runs the BFS hop query: "which symbols reference
// anything in frontier via structural, temporal, or test edges?"
// Returns (source_id, target_id, kind, confidence) tuples so the
// outer loop can track predecessors, edge kinds, and cumulative
// confidence for grouped output and confidence decay.
//
// Large frontiers are chunked to stay under SQLite's default
// SQLITE_MAX_VARIABLE_NUMBER (999) — at pitch scale (~30K symbols)
// frontiers are typically small, but the chunking guard keeps the
// function robust if a hot subject produces an unusually wide hop.
func expandFrontier(ctx context.Context, db *sql.DB, frontier []int64) ([]edgePair, error) {
	const chunk = 500
	var out []edgePair
	for start := 0; start < len(frontier); start += chunk {
		end := start + chunk
		if end > len(frontier) {
			end = len(frontier)
		}
		batch := frontier[start:end]

		placeholders := strings.Repeat("?,", len(batch))
		placeholders = placeholders[:len(placeholders)-1]

		q := `SELECT source_id, target_id, kind, confidence, file_id, line FROM sense_edges
		      WHERE target_id IN (` + placeholders + `)
		        AND source_id IS NOT NULL
		        AND kind IN (` + model.SQLKindList(TraversalKinds) + `)
		        AND confidence >= 0.1
		      UNION ALL ` + constructorCalls + placeholders + `)`

		args := make([]any, 0, 2*len(batch))
		for range 2 {
			for _, id := range batch {
				args = append(args, id)
			}
		}

		rows, err := db.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var p edgePair
			if err := rows.Scan(&p.source, &p.target, &p.kind, &p.confidence, &p.fileID, &p.line); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out = append(out, p)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

// constructorCalls selects the calls to a constructor: `new X()` is linked to
// the class X, so that X's callers are who creates it. A constructor has a name
// of its own, or its class's in the languages that write it so; in Go,
// Error.Error is a method like any other.
const constructorCalls = `SELECT e.source_id, c.id, e.kind, e.confidence, e.file_id, e.line
	FROM sense_symbols c
	JOIN sense_symbols class ON class.id = c.parent_id
	JOIN sense_files f ON f.id = c.file_id
	JOIN sense_edges e ON e.target_id = class.id AND e.kind = 'calls'
	WHERE e.source_id IS NOT NULL AND e.confidence >= 0.1 AND c.kind = 'method'
	  AND (c.name IN ('constructor', '__construct', '__init__')
	    OR (c.name = class.name AND f.language IN ('java', 'csharp')))
	  AND c.id IN (`

// incomingEdgeCounts returns each id's in-degree under the same edge
// predicate the BFS traverses: it reuses expandFrontier (same filter, same
// parameter chunking) and tallies pairs per target, so the count is
// "how many callers would the BFS discover behind this node". The BFS
// stops at a `tests` edge, so it is not one of them. Returns nil on
// query error; callers degrade to their in-degree-free ordering, mirroring
// the testFileFlags contract.
func incomingEdgeCounts(ctx context.Context, db *sql.DB, ids []int64) map[int64]int {
	pairs, err := expandFrontier(ctx, db, ids)
	if err != nil {
		return nil
	}
	counts := make(map[int64]int, len(ids))
	for _, p := range pairs {
		if p.kind != string(model.EdgeTests) {
			counts[p.target]++
		}
	}
	return counts
}

// Risk tier labels. Exported so CLI / MCP consumers can compare
// against named values instead of string literals. The pitch fixes
// the three tiers as the complete classifier vocabulary; adding a
// fourth tier would require re-shaping the formula, not just adding
// a constant.
const (
	RiskLow    = "low"
	RiskMedium = "medium"
	RiskHigh   = "high"
)

// Risk tier thresholds. Kept as named constants so a reader scanning
// classifyRisk sees the pitch numbers without context — "10" alone
// is arbitrary; "riskHighThreshold" is policy. The pitch explicitly
// says to extend this formula only when a real case proves three
// tiers insufficient, so the thresholds are fixed until then.
const (
	riskHighThreshold   = 10
	riskMediumThreshold = 3
)

// classifyRisk implements the pitch's three-tier formula:
//
//	direct_callers >= 10  → high
//	direct_callers >= 3   → medium
//	otherwise             → low
//
// When temporal coupling edges are present, risk is bumped to at
// least medium — a symbol with 0 structural callers but temporal
// coupling has hidden dependencies.
func classifyRisk(directCallers int, hasTemporal bool) (string, []string) {
	reasons := []string{directCallersReason(directCallers)}
	if hasTemporal {
		reasons = append(reasons, "temporal coupling detected (git co-change history)")
	}
	risk := RiskLow
	switch {
	case directCallers >= riskHighThreshold:
		risk = RiskHigh
	case directCallers >= riskMediumThreshold:
		risk = RiskMedium
	}
	if hasTemporal && risk == RiskLow {
		risk = RiskMedium
	}
	return risk, reasons
}

// directCallersReason formats the direct-caller count as a human
// sentence — "1 direct caller" vs "12 direct callers" — so the
// slice reads naturally in CLI or MCP output.
func directCallersReason(n int) string {
	if n == 1 {
		return "1 direct caller"
	}
	return fmt.Sprintf("%d direct callers", n)
}

// InterfaceMethod pairs a concrete method with an interface or trait method it
// implements, or with the method of a parent class it overrides (Class). direct
// says its type names the interface itself. Wide says a caller of it tells next
// to nothing about which implementation runs: every entity has HasId.getId, and
// all the code calls it.
type InterfaceMethod struct {
	Impl, Iface int64
	Class, Wide bool
	direct      bool
	ifaceType   int64
}

// wideInterface is how many types must extend or implement an interface, and
// how many calls its method must have, for the method to be wide. The types of
// tests do not count (see leaveOutFakes). With few
// callers a method is worth following however many implement it (a strategy
// with one dispatcher), and so is one with few implementations.
const wideInterface = 10

// InterfaceMethods returns the interface or trait methods the given
// concrete methods implement: a same-named method on an interface their type
// inherits (Go satisfaction, `impl Trait for Type`), directly or through a
// parent class or a parent interface. The method of a parent class that they
// override counts the same way. A call through either runs the concrete method,
// so its callers are the method's too. A fake in a test file is left out:
// production never runs it.
func InterfaceMethods(ctx context.Context, db *sql.DB, methodIDs []int64) ([]InterfaceMethod, error) {
	var out []InterfaceMethod
	for batch := range slices.Chunk(dropTestFileIDs(ctx, db, methodIDs, false), 500) {
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		var err error
		if out, err = appendInterfaceMethods(ctx, db, out, args); err != nil {
			return nil, err
		}
	}
	return out, leaveOutFakes(ctx, db, out)
}

// leaveOutFakes takes back Wide where few types outside tests implement the
// interface: a service with one implementation and a fake in each test that
// needs it is not implemented everywhere.
func leaveOutFakes(ctx context.Context, db *sql.DB, pairs []InterfaceMethod) error {
	wide := map[int64]bool{}
	for i, p := range pairs {
		if !p.Wide {
			continue
		}
		if _, known := wide[p.ifaceType]; !known {
			types, err := queryIDs(ctx, db, `SELECT DISTINCT source_id FROM sense_edges WHERE target_id = ? AND kind = 'inherits' AND source_id IS NOT NULL`, []any{p.ifaceType})
			if err != nil {
				return err
			}
			wide[p.ifaceType] = len(dropTestFileIDs(ctx, db, types, false)) > wideInterface
		}
		pairs[i].Wide = wide[p.ifaceType]
	}
	return nil
}

func appendInterfaceMethods(ctx context.Context, db *sql.DB, out []InterfaceMethod, methodIDs []any) ([]InterfaceMethod, error) {
	// height stops at 2, "not direct": counting on would make every turn of an
	// inheritance loop a new row, and the query would never end.
	rows, err := db.QueryContext(ctx, `WITH RECURSIVE above(impl, name, type, height) AS (
			SELECT id, name, parent_id, 0 FROM sense_symbols
			WHERE kind = 'method' AND id IN (?`+strings.Repeat(",?", len(methodIDs)-1)+`)
			UNION
			SELECT above.impl, above.name, e.target_id, min(above.height + 1, 2) FROM above
			JOIN sense_edges e ON e.source_id = above.type AND e.kind = 'inherits'
		)
		SELECT above.impl, m.id, iface.kind != 'interface', iface.kind = 'interface' AND min(above.height) = 1,
			(SELECT count(*) FROM sense_edges WHERE target_id = iface.id AND kind = 'inherits') > @wide
			AND (SELECT count(*) FROM sense_edges WHERE target_id = m.id AND kind = 'calls') > @wide,
			iface.id
		FROM above
		JOIN sense_symbols iface ON iface.id = above.type
		JOIN sense_symbols m ON m.parent_id = iface.id AND m.name = above.name AND m.id != above.impl
		WHERE iface.kind = 'interface' OR above.height > 0 AND `+sqlite.Overridable+`
		GROUP BY above.impl, m.id
		ORDER BY above.impl, m.id`, append(methodIDs, sql.Named("wide", wideInterface))...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var p InterfaceMethod
		if err := rows.Scan(&p.Impl, &p.Iface, &p.Class, &p.direct, &p.Wide, &p.ifaceType); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func loadChildIDs(ctx context.Context, db *sql.DB, parentIDs []int64) ([]int64, error) {
	if len(parentIDs) == 0 {
		return nil, nil
	}
	placeholders := strings.Repeat("?,", len(parentIDs))
	placeholders = placeholders[:len(placeholders)-1]
	q := `SELECT id FROM sense_symbols WHERE parent_id IN (` + placeholders + `)`
	args := make([]any, 0, len(parentIDs))
	for _, id := range parentIDs {
		args = append(args, id)
	}
	return queryIDs(ctx, db, q, args)
}

// queryIDs runs a query whose rows are one id each.
func queryIDs(ctx context.Context, db *sql.DB, q string, args []any) ([]int64, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// loadTestsTargeting returns the file paths of test files whose
// `tests` edges target any of the given symbol ids. Card 12's
// test-association extractor populates those edges; until then, this
// function naturally returns an empty slice because no tests edges
// exist yet.
func loadTestsTargeting(ctx context.Context, db *sql.DB, ids []int64) ([]string, error) {
	if len(ids) == 0 {
		return []string{}, nil
	}
	placeholders := strings.Repeat("?,", len(ids))
	placeholders = placeholders[:len(placeholders)-1]
	q := `SELECT DISTINCT f.path
	      FROM sense_edges e
	      LEFT JOIN sense_symbols s ON s.id = e.source_id
	      JOIN sense_files f ON f.id = COALESCE(s.file_id, e.file_id)
	      WHERE e.target_id IN (` + placeholders + `)
	        AND e.kind = 'tests'
	      ORDER BY f.path`
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if out == nil {
		out = []string{}
	}
	return out, rows.Err()
}
