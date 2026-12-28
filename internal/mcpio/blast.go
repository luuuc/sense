package mcpio

import (
	"context"
	"fmt"
	"maps"
	"math"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/luuuc/sense/internal/blast"
	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

const (
	tier1Cap = 200
	// directEnumCap bounds how many direct callers are enumerated inline.
	// On a high-fan-out hub a flat dump of all (up to tier1Cap) direct
	// callers is ~9k tokens in one tool result; the agent rarely needs the
	// full list as line-addressable entries. direct_callers_by_area carries
	// the true magnitude and structural shape, total_affected the true
	// count, so enumerating only the top slice keeps the response small
	// without hiding how big the radius is. The enumerated entries are the
	// actionable subset; the by-area map is the map of the rest. The
	// enumerated subset is the highest-confidence slice (see
	// BuildBlastResponse), so a modest cap still surfaces the most relevant
	// callers, still far under tier1Cap. 60 was chosen to hold recall: it
	// kept Opus's discourse cited-recall flat across three runs (30 was too
	// aggressive and dropped it). The weak/throttled-model case is NOT
	// proven safe — that bench scenario is too noisy to discriminate (see
	// the project memory on the small-subscription bench). directEnumCap and
	// BlastTokenBudget are two distinct knobs: this caps the COUNT of
	// enumerated callers; the budget is the token backstop that trims
	// further only when the enumerated subset (with its snippets) is itself
	// large enough to exceed the budget — at this cap it rarely fires.
	directEnumCap = 60
	// indirectEnumCap bounds the enumerated indirect_callers list. Indirect
	// callers are the weakest "what breaks?" signal (reached via N hops);
	// capping them keeps a high-fan-out blast small. total_affected still
	// reports every indirect caller in the radius. Measured on eight repos: a
	// large answer grows by some 450 to 1,250 tokens from 20 rows to 40, and by
	// as much again to 60, for fewer new chains.
	indirectEnumCap = 40
	// indirectLead is how many of them come in the order of
	// spanIndirectByFile. The rest are chosen by chainEndsNext, and are the
	// first to go when the response is over its budget.
	indirectLead     = 20
	tier2ExamplesCap = 5
	// blastTestExamplesCap bounds the affected-test sample kept when a
	// response must be trimmed to fit a token budget. tests_affected_count
	// still reports the true total.
	blastTestExamplesCap = 10
)

// spanIndirectByFile reorders tier-1 indirect hops so the enumerated subset
// SPANS files instead of sampling one corner — the indirect analog of
// enumerateByArea (which keys on AREA; this keys on the caller's DEFINING
// file, because the enemy here is intra-file decomposition chains — the
// engine's capResults analog keys on the call-site file, equivalent in
// practice). Pass 1 keeps, in original order, each hop whose file is not
// already shown (by ANY direct caller — a coarse seed: some of those files
// may themselves fall past the direct enumeration cap — by affected_tests, or
// by an earlier pick); pass 2 appends the deferred same-file hops in original order. On a
// hub whose traversal yields 20+ intra-file decomposition chains (Foo.run
// via Foo._helper, the direct caller's own file) before any cross-file
// dependent, the cross-file hops are the only reach the indirect tier adds
// and must not lose every enumeration slot to duplicates (pretix's
// reverse-manager dependents before this). A zero FileID (unknown file)
// always counts as new, mirroring the engine's nil-FileID policy.
// A synthetic plumbing hop (mediator:M, laravel-listen:E) goes after both
// passes and claims no file: it sits in the same file as the real dependent
// it leads to, and must not push that dependent past the cap.
// Deterministic: every pass preserves the engine's order.
func spanIndirectByFile(hops []blast.CallerHop, shown []model.Symbol) []blast.CallerHop {
	seen := make(map[int64]bool, len(shown)+len(hops))
	for _, d := range shown {
		seen[d.FileID] = true
	}
	ordered := make([]blast.CallerHop, 0, len(hops))
	var deferred, plumbing []blast.CallerHop
	for _, hop := range hops {
		if extract.IsSyntheticQualified(hop.Symbol.Qualified) {
			plumbing = append(plumbing, hop)
			continue
		}
		if hop.Symbol.FileID != 0 && seen[hop.Symbol.FileID] {
			deferred = append(deferred, hop)
			continue
		}
		seen[hop.Symbol.FileID] = true
		ordered = append(ordered, hop)
	}
	return append(append(ordered, deferred...), plumbing...)
}

// chainEndsNext reorders what comes after the lead: production before tests,
// then callers that no production code in the list calls. Such a caller is
// where a chain starts (a controller, a job, a command) or where the walk
// stopped, and its row names the step below it as well: two callers for the
// price of one.
func chainEndsNext(hops []blast.CallerHop, files FileLookup) []blast.CallerHop {
	if len(hops) <= indirectLead {
		return hops
	}
	isTest := func(hop blast.CallerHop) bool {
		path, _ := files(hop.Symbol.FileID)
		return IsTestPath(path)
	}
	called := make(map[int64]bool, len(hops))
	for _, hop := range hops {
		if !isTest(hop) {
			called[hop.Via.ID] = true
		}
	}
	rank := func(hop blast.CallerHop) int {
		n := 0
		if isTest(hop) {
			n = 2
		}
		if called[hop.Symbol.ID] || extract.IsSyntheticQualified(hop.Symbol.Qualified) {
			n++
		}
		return n
	}
	slices.SortStableFunc(hops[indirectLead:], func(a, b blast.CallerHop) int { return rank(a) - rank(b) })
	return hops
}

// clearRetainedString builds a shed step for one string enrichment field.
func clearRetainedString(field func(*BlastRetained) *string) func(*BlastRetained) bool {
	return func(r *BlastRetained) bool {
		f := field(r)
		if *f == "" {
			return false
		}
		*f = ""
		return true
	}
}

// clearRetainedStamp is the shed step for the via_satisfiers annotation. It
// sheds like any other enrichment because it IS one: the row's claim stands
// without it, and a row is strictly worth more than a caution number about
// the row (measured the hard way: stamping every row unshed pushed 17 of
// dolt's 53 holders, 7 of them gold, off a paid-win response).
func clearRetainedStamp(r *BlastRetained) bool {
	if r.ViaSatisfiers == 0 {
		return false
	}
	r.ViaSatisfiers = 0
	return true
}

// shedRetainedField strips one enrichment field from retained rows,
// tail-first in trimStep batches, until the response fits the budget or
// every row's field is already empty.
func shedRetainedField(resp *BlastResponse, budget int, strip func(*BlastRetained) bool) {
	i := len(resp.RetainedViaInterfaces) - 1
	for i >= 0 && estimateBlastWireTokens(resp) > budget {
		for range trimStep(i + 1) {
			if strip(&resp.RetainedViaInterfaces[i]) {
				// Set at the first strip so the flag's own bytes are
				// priced by every estimate from here on; a post-loop set
				// would break the fit this pass just found and push the
				// NEXT pass into stripping out of order.
				resp.Truncated = true
				resp.RetainedTrimmed = true
			}
			i--
			if i < 0 {
				break
			}
		}
	}
}

// ApplyBlastBudget trims a blast response in least-relevant-first order
// until its estimated token count fits within budget. Summary counts
// (total_affected, tests_affected_count, references.count) are never
// reduced — only the enumerated lists shrink — so the headline answer
// stays truthful and reachable even when the body is capped. Any trim
// sets Truncated. A non-positive budget disables trimming. The last hidden
// holder may sit just past the budget: see keepOneHolder.
//
// Applied on the MCP path only — the token budget is an LLM-context
// concern. The CLI emits the full (untrimmed) response for piping to
// jq and friends, so the two surfaces can diverge by design. Because
// this path is MCP-only, the estimate prices the COMPACT marshal the
// transport actually sends (estimateBlastWireTokens): pretty-pricing
// was charging ~25% phantom indentation against the budget, which on
// a hub subject trimmed away real content the wire had room for.
func ApplyBlastBudget(resp *BlastResponse, budget int) {
	if budget <= 0 {
		return
	}
	// 0. A later page of the ring is asked for its hidden holders. The holders
	// by field came with the first page and can fill the budget twice over.
	if resp.RetainedOffset > 0 && !resp.hasViews && estimateBlastWireTokens(resp) > budget && len(resp.AffectedViaComposition) > 0 {
		resp.AffectedViaComposition = nil
		resp.Truncated = true
	}
	// 1. Affected-test sample: tests_affected_count carries the real total.
	if estimateBlastWireTokens(resp) > budget && len(resp.AffectedTests) > blastTestExamplesCap {
		resp.AffectedTests = resp.AffectedTests[:blastTestExamplesCap]
		resp.Truncated = true
	}
	// 2. Call-site snippets are supporting detail; a caller's identity is
	// the decision-relevant signal for "what breaks?". Those of tests go before
	// any caller does, the rest before any that is not an extra: the indirect
	// callers past the lead only fill the room that is left.
	shedCallSites(resp, budget, func(c BlastCaller) bool { return IsTestPath(c.File) })
	shedIndirectRest(resp, budget)
	for len(resp.IndirectCallers) > indirectLead && estimateBlastWireTokens(resp) > budget {
		resp.IndirectCallers = resp.IndirectCallers[:len(resp.IndirectCallers)-1]
		resp.Truncated = true
	}
	shedCallSites(resp, budget, func(BlastCaller) bool { return true })
	// 3. Indirect callers are a weaker signal than direct callers.
	for estimateBlastWireTokens(resp) > budget && len(resp.IndirectCallers) > 0 {
		n := len(resp.IndirectCallers)
		resp.IndirectCallers = resp.IndirectCallers[:n-trimStep(n)]
		resp.Truncated = true
	}
	// 4. Tier-2 reference examples are pure duplication under pressure;
	// every example is an entry the subclass/composition/includes lists
	// already enumerate in full — so they shed before any content-bearing
	// group. references.count keeps the magnitude.
	if estimateBlastWireTokens(resp) > budget && len(resp.References.Examples) > 0 {
		resp.References.Examples = resp.References.Examples[:0]
		resp.Truncated = true
	}
	// 5. The affected-test sample is illustrative; tests_affected_count
	// carries the true total, so the sample empties before answer content.
	if estimateBlastWireTokens(resp) > budget && len(resp.AffectedTests) > 0 {
		resp.AffectedTests = resp.AffectedTests[:0]
		resp.Truncated = true
	}
	// 6. Chains and carrier names are enrichment on retained rows, not the
	// rows' claim: strip them tail-first (chains, the heavier field, first)
	// before any whole row sheds, so a squeeze costs proof detail before it
	// costs a holder (count- and gold-preserving; measured live: the 0.7
	// band sat near budget and the carrier bytes alone tipped it into
	// dropping rows). Strips batch by trimStep: the estimator re-marshals
	// the whole response per probe, and one-field-per-marshal cost 8.2ms on
	// a 100-row hub (measured) for precision no consumer can observe.
	// Stripping sets retained_trimmed, which is priced through every
	// subsequent estimate like any other content, so no later stage can be
	// surprised by it and no revert dance is needed.
	shedRetainedField(resp, budget, clearRetainedString(func(r *BlastRetained) *string { return &r.Chain }))
	shedRetainedField(resp, budget, clearRetainedString(func(r *BlastRetained) *string { return &r.Carrier }))
	shedRetainedField(resp, budget, clearRetainedStamp)
	// The stamp shed may have removed the last stamp, which retires the
	// sentence explaining it: give that budget back to the rows BEFORE the
	// row shed decides whether any must go.
	resolveRetainedPage(resp)
	// 7. Retained holders carry a weaker claim than any direct caller, so
	// they shed next. RetainedCount is never reduced — a trimmed group is
	// self-evident from count > len(entries): and the paging sentence is
	// re-rendered over the survivors, so a shed page still names the offset
	// that resumes it. Budget pressure moves the page boundary; it never
	// makes the ring end silently. One row stays, or the next page would
	// start where this one did.
	// The sentence is re-rendered INSIDE the loop so every estimate prices
	// the disclosure it will actually ship with; deferring it to after the
	// loop would grow the response past the fit the loop just found.
	limit := budget
	if resp.hasViews {
		limit = fitViews(resp, budget)
	} else {
		limit += keepOneHolder(resp, budget)
	}
	// 8. Direct callers last; keep at least one. total_affected still
	// reports how many exist beyond what is shown.
	for estimateBlastWireTokens(resp) > limit && len(resp.DirectCallers) > 1 {
		n := len(resp.DirectCallers)
		resp.DirectCallers = resp.DirectCallers[:n-trimStep(n-1)]
		resp.Truncated = true
	}
	// 9. The certain views go last.
	if resp.hasViews {
		shedRetainedRows(resp, limit, 1)
	}
	// Budget trimming may have dropped callers — recompute the verdict so
	// "complete" never survives a trim that actually shed dependents.
	if resp.Completeness != nil {
		resp.Completeness = blastCompleteness(resp, resp.TotalAffected)
	}
}

// addIndirectRest names an indirect caller past the enumeration cap under its
// file.
func (resp *BlastResponse) addIndirectRest(file string, caller model.Symbol) {
	if resp.IndirectRest == nil {
		resp.IndirectRest = map[string][]string{}
	}
	resp.IndirectRest[file] = append(resp.IndirectRest[file], fmt.Sprintf("%s:%d", qualifiedOrName(caller), caller.LineStart))
}

// shedIndirectRest drops the callers named by file, the last file first, while
// the response is over budget.
func shedIndirectRest(resp *BlastResponse, budget int) {
	files := slices.Sorted(maps.Keys(resp.IndirectRest))
	for i := len(files) - 1; i >= 0 && estimateBlastWireTokens(resp) > budget; i-- {
		delete(resp.IndirectRest, files[i])
		resp.Truncated = true
	}
}

// shedCallSites drops the snippets of the direct callers that match, when the
// response is over budget.
func shedCallSites(resp *BlastResponse, budget int, match func(BlastCaller) bool) {
	if estimateBlastWireTokens(resp) <= budget {
		return
	}
	for i, c := range resp.DirectCallers {
		if c.CallSite != nil && match(c) {
			resp.DirectCallers[i].CallSite = nil
			resp.Truncated = true
		}
	}
}

// estimateBlastWireTokens prices a blast response as the MCP transport
// sends it: the compact marshal (MarshalBlastCompact), at the shared
// 4-chars-per-token heuristic. The generic estimateJSONTokens prices the
// pretty marshal — correct for surfaces that ship pretty JSON, but the
// blast budget is applied on the MCP path only, and charging indentation
// that never reaches the wire trims real content for nothing.
func estimateBlastWireTokens(resp *BlastResponse) int {
	out, err := marshalCompact(*resp)
	if err != nil {
		return math.MaxInt
	}
	return len(out) / 4
}

// trimStep returns how many trailing items to drop this iteration —
// ~10% of what remains, at least 1 — so trimming a long list converges
// in a handful of marshal passes instead of one pass per dropped item.
func trimStep(n int) int {
	if step := n / 10; step > 1 {
		return step
	}
	return 1
}

// SeenFunc reports whether a symbol id was already returned to this MCP
// session by an earlier sense_graph/sense_blast call. A nil SeenFunc (the
// CLI path and most tests) means "nothing seen yet" — every caller is
// enumerated, so output is byte-identical to the un-deduplicated build.
type SeenFunc func(int64) bool

// seen is the nil-safe predicate: a nil SeenFunc reports false for every id.
func (f SeenFunc) seen(id int64) bool { return f != nil && f(id) }

// BuildBlastResponse assembles a wire BlastResponse from the blast
// engine's Result plus a file-path lookup for caller symbols. Results
// are partitioned by relevance tier:
//   - Tier 1 (breaks): full detail, capped at 200 items
//   - Tier 2 (references): count + top 5 examples
//   - Tier 3 (tests): count only
//
// This is the CLI/test entry point — it enumerates every caller. The MCP
// handler calls BuildBlastResponseSeen to collapse callers the session
// already received from an earlier sense_graph/sense_blast call.
func BuildBlastResponse(ctx context.Context, r blast.Result, files FileLookup, snippets *SnippetReader) BlastResponse {
	return BuildBlastResponseSeen(ctx, r, files, snippets, nil)
}

// BuildBlastResponseSeen is BuildBlastResponse plus per-session deduplication:
// a tier-1 direct caller whose id satisfies seen is dropped from the inline
// direct_callers enumeration and counted into seen_elsewhere instead. The
// magnitude fields (total_affected, direct_callers_by_area) and the
// completeness verdict are computed from the FULL caller set, so the collapse
// saves tokens without hiding radius — the agent already holds the collapsed
// callers from the prior call.
func BuildBlastResponseSeen(ctx context.Context, r blast.Result, files FileLookup, snippets *SnippetReader, seen SeenFunc) BlastResponse {
	resp := BlastResponse{
		Symbol:             qualifiedOrName(r.Symbol),
		Risk:               r.Risk,
		RiskFactors:        append([]string{}, r.RiskReasons...),
		AffectedTests:      append([]string{}, r.AffectedTests...),
		TotalAffected:      r.TotalAffected,
		TestsAffectedCount: len(r.AffectedTests),
		Truncated:          r.Truncated,
	}

	hasTiers := len(r.SymbolTiers) > 0
	tier1Count := 0
	directTier1 := 0
	var tier2All []BlastCaller

	var tier1Direct []rankedCaller
	seenCount := 0
	var seenFiles []string

	for _, c := range r.DirectCallers {
		var file string
		if path, ok := files(c.FileID); ok {
			file = path
		}
		entry := BlastCaller{
			Symbol:      qualifiedOrName(c),
			File:        file,
			Relation:    directRelation(r, c.ID),
			LineStart:   c.LineStart,
			LineEnd:     c.LineEnd,
			Ref:         FormatRef(file, c.LineStart),
			ViaTemporal: r.DirectTemporalIDs[c.ID],
			CallSite:    snippets.ReadBlastEdgeSite(ctx, c.ID, r.DirectEdgeSites, files),
		}

		if !hasTiers || r.SymbolTiers[c.ID] == blast.TierBreaks {
			// Every tier-1 direct caller feeds the by-area map (the true
			// structural shape) and the directTier1 magnitude count, but only
			// directEnumCap are enumerated inline (the actionable subset).
			// Both run BEFORE the seen-collapse so the magnitude reflects the
			// full set regardless of how many callers the session already has.
			addArea(&resp.DirectCallersByArea, file)
			directTier1++
			// Collapse a caller the session already received from an earlier
			// sense_graph/sense_blast call: count it for seen_elsewhere and
			// skip the inline enumeration. Only this specific id is collapsed
			// — never the whole list — so unseen callers stay fully listed.
			if seen.seen(c.ID) {
				seenCount++
				seenFiles = append(seenFiles, file)
				continue
			}
			tier1Direct = append(tier1Direct, rankedCaller{entry: entry, area: areaOf(file), id: c.ID, conf: r.DirectConfidence[c.ID], fan: r.CallerFan[c.ID]})
		} else {
			tier2All = append(tier2All, entry)
		}
	}

	// Enumerate inline breadth-first across areas. Only the enumerated
	// callers carry file:line and are citable, so the subset must span the
	// blast radius rather than sample one corner of it. On a high-fan-out
	// hub every direct caller often has confidence 1.0, so a flat conf-DESC
	// rank degenerates to id-ASC, and IDs cluster by scan directory — the
	// top-cap slice ends up entirely in one big low-ID area while every
	// scattered area is crowded out. Instead: group by area, then round-
	// robin so each area surfaces its best exemplar before any area
	// surfaces a second. Within an area the exemplar is the existing signal
	// (confidence DESC, then ID ASC); areas are visited by descending area
	// count, tiebreak area-name ASC, so the selection and its order are
	// fully deterministic. The by-area map and total_affected still carry
	// the full magnitude.
	resp.DirectCallers = enumerateByArea(tier1Direct, directEnumCap)
	if seenCount > 0 {
		note := fmt.Sprintf("%d of %d direct callers were already returned by an earlier sense_graph/sense_blast call in this session; only new callers are listed.",
			seenCount, directTier1)
		if seenCount == directTier1 {
			// All direct callers were already shown — there is no "new" subset.
			note = fmt.Sprintf("all %d direct callers were already returned by an earlier sense_graph/sense_blast call in this session; see that response for the list.",
				directTier1)
		}
		resp.SeenElsewhere = &SeenSummary{Count: seenCount, Note: note}
	}
	// Charge the full tier-1 direct count against the shared tier1Cap so
	// indirect enumeration keeps its prior ceiling even though only the top
	// directEnumCap direct callers are enumerated inline. Indirect callers
	// are additionally bounded by indirectEnumCap: on a high-fan-out hub they
	// must not expand to fill the room freed by capping the direct list, or
	// the response stays large for the weakest signal.
	tier1Count = directTier1
	tier1Hops := make([]blast.CallerHop, 0, len(r.IndirectCallers))
	shown := slices.Clone(r.DirectCallers)
	for _, hop := range r.IndirectCallers {
		if r.SymbolTiers[hop.Symbol.ID] == blast.TierTests {
			shown = append(shown, hop.Symbol) // affected_tests names its file
		}
		if !hasTiers || r.SymbolTiers[hop.Symbol.ID] == blast.TierBreaks {
			tier1Hops = append(tier1Hops, hop)
		} else {
			var file string
			if path, ok := files(hop.Symbol.FileID); ok {
				file = path
			}
			tier2All = append(tier2All, BlastCaller{
				Symbol:    qualifiedOrName(hop.Symbol),
				File:      file,
				LineStart: hop.Symbol.LineStart,
				LineEnd:   hop.Symbol.LineEnd,
				Ref:       FormatRef(file, hop.Symbol.LineStart),
			})
		}
	}
	for _, hop := range chainEndsNext(spanIndirectByFile(tier1Hops, shown), files) {
		var file string
		if path, ok := files(hop.Symbol.FileID); ok {
			file = path
		}
		if tier1Count >= tier1Cap || len(resp.IndirectCallers) >= indirectEnumCap {
			resp.addIndirectRest(file, hop.Symbol)
			continue
		}
		resp.IndirectCallers = append(resp.IndirectCallers, BlastIndirect{
			Symbol:      qualifiedOrName(hop.Symbol),
			Via:         qualifiedOrName(hop.Via),
			Hops:        hop.Hops,
			LineStart:   hop.Symbol.LineStart,
			LineEnd:     hop.Symbol.LineEnd,
			Ref:         FormatRef(file, hop.Symbol.LineStart),
			ViaTemporal: hop.ViaTemporal,
		})
		tier1Count++
	}

	for _, s := range r.AffectedSubclasses {
		var file string
		if path, ok := files(s.FileID); ok {
			file = path
		}
		entry := BlastCaller{Symbol: qualifiedOrName(s), File: file, Relation: "inherits " + r.Symbol.Name, LineStart: s.LineStart, LineEnd: s.LineEnd, Ref: FormatRef(file, s.LineStart)}
		resp.AffectedSubclasses = append(resp.AffectedSubclasses, entry)
		tier2All = append(tier2All, entry)
	}
	for _, s := range r.AffectedViaComposition {
		var file string
		if path, ok := files(s.FileID); ok {
			file = path
		}
		entry := BlastCaller{Symbol: qualifiedOrName(s), File: file, Relation: "composes " + r.Symbol.Name, LineStart: s.LineStart, LineEnd: s.LineEnd, Ref: FormatRef(file, s.LineStart), id: s.ID}
		resp.AffectedViaComposition = append(resp.AffectedViaComposition, entry)
		tier2All = append(tier2All, entry)
	}
	for _, s := range r.AffectedViaIncludes {
		var file string
		if path, ok := files(s.FileID); ok {
			file = path
		}
		entry := BlastCaller{Symbol: qualifiedOrName(s), File: file, Relation: "includes " + r.Symbol.Name, LineStart: s.LineStart, LineEnd: s.LineEnd, Ref: FormatRef(file, s.LineStart)}
		resp.AffectedViaIncludes = append(resp.AffectedViaIncludes, entry)
		tier2All = append(tier2All, entry)
	}

	// Retained holders are a MAY-claim, weaker than every affected_* group:
	// they stay out of tier2All (references.count), the production/test
	// segmentation, affected_files, and the completeness arithmetic — their
	// own count field is the only place they are tallied.
	resp.ImportersNotReached = r.ImportersNotReached
	resp.ImportersNotReachedCount = r.ImportersNotReachedCount
	if r.ImportersNotReachedCount > 0 {
		resp.ImportersNote = "These files import the subject and no call edge reaches them; " +
			"on a facade the static call is routed by __callStatic, so the import is the only " +
			"recorded evidence. Not counted in total_affected."
	}

	resp.RetainedViaInterfaces = retainedRows(r, files)
	// The note is emitted for an excluded-but-empty ring too: a ring emptied
	// by the purity filter is indistinguishable from a subject nothing
	// launders, and the difference is exactly what the consumer must see.
	if len(resp.RetainedViaInterfaces) > 0 || r.RetainedPurity.Excluded > 0 {
		resp.RetainedCount = r.RetainedCount
		resp.RetainedOffset = r.RetainedOffset
		resp.retainedFingerprint = r.RetainedFingerprint
		resp.hasViews = r.RetainedViews > 0
		resp.retainedBaseNote = retainedNote(r)
		resolveRetainedPage(&resp)
	}

	examples := tier2All
	if len(examples) > tier2ExamplesCap {
		examples = examples[:tier2ExamplesCap]
	}
	resp.References = BlastTierSummary{
		Count:    len(tier2All),
		Examples: examples,
	}

	resp.SnippetsTruncated = snippets.Truncated(len(r.DirectCallers))

	resp.AffectedSymbols = r.TotalAffected
	resp.GraphEdgesTraversed = r.EdgesTraversed
	resp.Note = "affected_symbols counts unique symbols in the blast radius — not source-level references or graph edges traversed. total_affected is an alias for affected_symbols."

	segmentBlastCallers(&resp)

	if r.TotalAffected == 0 && r.SubjectHasCallees {
		resp.VerifyHint = "This symbol has outgoing calls but zero incoming callers in the index. This is unusual — verify with grep before concluding it's unused."
	}

	if subjectFile, ok := files(r.Symbol.FileID); ok {
		resp.IndexCaveat = IndexCaveat(subjectFile)
		// view_edges comes from the engine's ViewReached flag, not from
		// DirectCallers: a view edge has a NULL source_id, so the view never
		// appears as a caller symbol — only the engine's direct edge-table
		// check sees it.
		resp.ViewEdges = viewEdgesSignal(subjectFile, r.ViewReached)
	}

	uniqueFiles := countUniqueBlastFiles(resp, seenFiles...)
	resp.AffectedFiles = uniqueFiles
	resp.SenseMetrics = BlastMetrics{
		SymbolsTraversed:          1 + len(r.DirectCallers) + len(r.IndirectCallers),
		EstimatedFileReadsAvoided: uniqueFiles,
		EstimatedTokensSaved:      uniqueFiles * AvgTokensPerFile,
	}
	resp.BeyondMaxHops, resp.maxHops, resp.capped = r.BeyondMaxHops, r.MaxHops, r.Capped
	resp.Completeness = blastCompleteness(&resp, r.TotalAffected)
	return resp
}

// retainedNote assembles the retention group's shared semantics in the order
// that lets a reader stop early: the STRUCTURAL FACTS the index actually
// holds, then the one thing that stays unverified about them, then what the
// ring refused to launder through. The separation is the point:
// a group whose facts and guesses read as one paragraph
// is a group an agent either over-trusts or throws away whole. Kept in one
// builder so the fact list, the may-claim, and the purity disclosure cannot
// drift apart.
func retainedNote(r blast.Result) string {
	var b strings.Builder
	if r.RetainedCount > 0 {
		b.WriteString("as indexed: the holder declares a `via`-typed field; `carrier` concretely satisfies `via`; " +
			"`chain` is a declared containment path carrier→" + r.Symbol.Name + ". Unverified, and the only " +
			"unverified part: which satisfier the field holds at runtime, so each row may retain " + r.Symbol.Name +
			", one interface indirection deep. Not in total_affected; blast a listed holder to go deeper.")
	}
	if excl := retainedExclusionClause(r.RetainedPurity); excl != "" {
		if b.Len() > 0 {
			b.WriteString(" ")
		}
		b.WriteString(excl)
	}
	return b.String()
}

// shortenHolderRows drops from each holder row what the answer says elsewhere:
// ref carries the file and line, and the group's name the relation. A SwiftUI
// app's hub service has over a hundred holders and as many views behind them;
// at full length the two together outgrow what a client shows inline. It runs
// after every count that reads a row's file.
func shortenHolderRows(resp *BlastResponse, budget int) {
	if estimateBlastWireTokens(resp) <= budget {
		return
	}
	for _, group := range [][]BlastCaller{resp.AffectedSubclasses, resp.AffectedViaComposition, resp.AffectedViaIncludes} {
		for i, row := range group {
			if row.Ref != "" {
				group[i] = BlastCaller{Symbol: row.Symbol, Ref: row.Ref, ViaTemporal: row.ViaTemporal, id: row.id}
			}
		}
	}
}

// dropRepeatedHolders leaves out of the composition rows each holder that a
// certain view row on this page names as its `via`: the view row says the same,
// and on a hub service these repeats take the room of the next page's views. A
// nested holder keeps its row, since `via` gives only its last name.
func dropRepeatedHolders(resp *BlastResponse) {
	named := map[int64]string{}
	for _, row := range resp.RetainedViaInterfaces {
		if row.certain {
			named[row.viaID] = row.Via
		}
	}
	kept := make([]BlastCaller, 0, len(resp.allHolders))
	for _, h := range resp.allHolders {
		if via, ok := named[h.id]; !ok || via != h.Symbol {
			kept = append(kept, h)
		}
	}
	resp.AffectedViaComposition = kept
	resp.repeatedHolders = len(resp.allHolders) - len(kept)
	resolveRetainedPage(resp)
}

// retainedRows words the holders of the retained ring.
func retainedRows(r blast.Result, files FileLookup) []BlastRetained {
	var rows []BlastRetained
	certain := leadingViewRows(r.RetainedViaInterfaces)
	for i, rh := range r.RetainedViaInterfaces {
		file, _ := files(rh.Symbol.FileID)
		row := BlastRetained{
			Symbol:        qualifiedOrName(rh.Symbol),
			Ref:           FormatRef(file, rh.Symbol.LineStart),
			Via:           rh.Via.Name,
			ViaSatisfiers: rh.ViaSatisfiers,
			viaID:         rh.Via.ID,
			view:          rh.View,
			certain:       i < certain,
			guess:         rh.Guess,
		}
		if rh.Carrier.ID != 0 {
			row.Carrier = qualifiedOrName(rh.Carrier)
		}
		names := make([]string, 0, len(rh.Chain))
		for _, s := range rh.Chain {
			names = append(names, qualifiedOrName(s))
		}
		row.Chain = strings.Join(names, " > ")
		rows = append(rows, row)
	}
	return rows
}

// directRelation says how a direct caller reaches the subject.
func directRelation(r blast.Result, caller int64) string {
	if r.DirectReferences[caller] {
		return "references " + r.Symbol.Name
	}
	if r.DirectThroughInterface[caller] {
		return "calls " + r.Symbol.Name + " through an interface"
	}
	if r.SymbolTiers[caller] == blast.TierTests {
		return "tests " + r.Symbol.Name
	}
	return "calls " + r.Symbol.Name
}

// shedRetainedRows drops rows off the end of the ring, never the first keep,
// until the answer fits limit.
//
// ONE row per pass, not the trimStep batch the other lists use: a batch
// overshoots by up to 10% of the ring, and on a ring that saturates the budget
// exactly (dolt: 53 rows) that overshoot is measured in gold holders. The extra
// marshals buy back real answer.
func shedRetainedRows(resp *BlastResponse, limit, keep int) {
	for len(resp.RetainedViaInterfaces) > keep && estimateBlastWireTokens(resp) > limit {
		resp.RetainedViaInterfaces = resp.RetainedViaInterfaces[:len(resp.RetainedViaInterfaces)-1]
		resp.Truncated = true
		if resp.repeatedHolders > 0 {
			dropRepeatedHolders(resp) // a model whose views all went is a row again
		}
		resolveRetainedPage(resp)
	}
}

// keepOneHolder sheds the ring down to its first row at most, and returns the
// room that row needs beyond the budget. A caller dropped for it could not be
// asked for again, a holder can.
func keepOneHolder(resp *BlastResponse, budget int) int {
	shedRetainedRows(resp, budget, 1)
	if len(resp.RetainedViaInterfaces) != 1 {
		return 0
	}
	with := estimateBlastWireTokens(resp)
	bare := *resp
	bare.RetainedViaInterfaces = nil
	resolveRetainedPage(&bare)
	return with - estimateBlastWireTokens(&bare)
}

// fitViews makes room for SwiftUI views and returns the limit the rest of the
// answer has to fit. Views get half as much again as the budget, which a client
// still shows inline; every other uncertain row stays within the budget itself.
// The uncertain views go first, the certain ones not here: they are declared
// facts, like the composition rows, and outlive the direct callers.
func fitViews(resp *BlastResponse, budget int) int {
	limit := budget * 3 / 2
	shortenHolderRows(resp, budget)
	shedRetainedRows(resp, budget, max(1, viewRows(resp.RetainedViaInterfaces)))
	if estimateBlastWireTokens(resp) > limit {
		resp.allHolders = resp.AffectedViaComposition
		dropRepeatedHolders(resp)
	}
	shedRetainedRows(resp, limit, max(1, certainRows(resp.RetainedViaInterfaces)))
	return limit
}

// viewRows counts the leading rows that are SwiftUI views, certain or not.
func viewRows(rows []BlastRetained) int {
	n := 0
	for n < len(rows) && (rows[n].certain || rows[n].view) {
		n++
	}
	return n
}

// certainRows counts the leading rows that are declared facts.
func certainRows(rows []BlastRetained) int {
	n := 0
	for n < len(rows) && rows[n].certain {
		n++
	}
	return n
}

// leadingViewRows counts the SwiftUI views held through a model at the head of
// the page, where the ring's order puts them.
func leadingViewRows(rows []blast.RetainedHolder) int {
	n := 0
	for n < len(rows) && rows[n].ThroughModel() {
		n++
	}
	return n
}

// resolveRetainedPage recomputes everything that depends on WHICH ring rows
// actually survived: the resume offset, the page fingerprint, and the note.
// Re-run after every pass that drops rows or annotations, so none of the three
// can describe rows that are no longer there.
//
// Where the page facts live is a deliberate split. The numbers ride structured
// fields (retained_via_interfaces_count, retained_offset, retained_next_offset,
// retained_index_fingerprint) and NOT prose: a ring can saturate the token
// budget exactly (dolt: 53 rows at 8000/8000), and there a sentence restating
// those fields costs a holder. Prose is reserved for what no field can carry ,
// the group's semantics and the purity refusal.
func resolveRetainedPage(resp *BlastResponse) {
	shown := len(resp.RetainedViaInterfaces)
	end := resp.RetainedOffset + shown
	resp.RetainedNextOffset = 0
	if end < resp.RetainedCount {
		resp.RetainedNextOffset = end
	}

	// The fingerprint validates a UNION of pages. A complete ring has no
	// second page to union with, so publishing it there is pure cost.
	resp.RetainedFingerprint = ""
	if resp.RetainedOffset > 0 || resp.RetainedNextOffset > 0 {
		resp.RetainedFingerprint = resp.retainedFingerprint
	}

	clauses := append([]string{resp.retainedBaseNote}, viewClauses(resp)...)
	if anyRetainedStamped(resp.RetainedViaInterfaces) {
		clauses = append(clauses, "`via_satisfiers` counts concretes satisfying `via` index-wide (higher = "+
			"likelier to hold something else).")
	}

	out := make([]string, 0, len(clauses))
	for _, c := range clauses {
		if c != "" {
			out = append(out, c)
		}
	}
	resp.RetainedNote = strings.Join(out, " ")
}

// viewClauses says how sure the SwiftUI views on the page are. It counts the
// rows shown, not the ring's, so the count never points past the page.
func viewClauses(resp *BlastResponse) []string {
	var out []string
	if n := certainRows(resp.RetainedViaInterfaces); n > 0 {
		out = append(out, fmt.Sprintf("Except the first %d row(s), which are certain: SwiftUI views whose `via` is a "+
			"concrete model that stores %s: itself, by inheritance, in a nested type, or as a protocol only %[2]s "+
			"implements.", n, resp.Symbol))
	}
	if resp.repeatedHolders > 0 {
		out = append(out, fmt.Sprintf("%d of those models hold %s directly and are not repeated in affected_via_composition.",
			resp.repeatedHolders, resp.Symbol))
	}
	if slices.ContainsFunc(resp.RetainedViaInterfaces, func(r BlastRetained) bool { return r.guess }) {
		out = append(out, "A later row whose `via` is a class is a view behind a model, where several types have the "+
			"same name and the index took the nearest: open it to confirm.")
	}
	return out
}

// anyRetainedStamped reports whether at least one shown row still carries its
// via_satisfiers annotation.
func anyRetainedStamped(rows []BlastRetained) bool {
	for _, r := range rows {
		if r.ViaSatisfiers != 0 {
			return true
		}
	}
	return false
}

// retainedExclusionClause states the purity refusal as a fact plus its
// reason: satisfiers declared in test files were not nominated as carriers,
// so interfaces only a test double satisfies contributed no rows at all.
func retainedExclusionClause(p blast.RetentionPurity) string {
	if p.Excluded == 0 {
		return ""
	}
	clause := fmt.Sprintf("%d test-file satisfier(s) refused as carriers", p.Excluded)
	if len(p.Names) > 0 {
		clause += ": " + strings.Join(p.Names, ", ")
		if p.Excluded > len(p.Names) {
			clause += ", …"
		}
	}
	return clause + ". Interfaces they alone satisfy contribute no rows."
}

// blastCompleteness builds the consolidated stop/verify verdict.
// "complete" means the enumerated set IS the full
// statically-resolvable dependent set — the agent should act on it and
// NOT re-grep. It is deliberately conservative: any budget trim, a hit on
// the direct-caller cap, or affected symbols left un-enumerated downgrades
// to "partial". Dynamic-dispatch residual is left to index_caveat and
// never folded into "complete", so the verdict can't over-claim into a
// duck-typed gap (the Lobsters failure mode).
func blastCompleteness(resp *BlastResponse, totalAffected int) *Completeness {
	// Direct callers collapsed into seen_elsewhere are NOT hidden: the agent
	// already received them from an earlier call this session, so they count
	// as resolved. Folding the seen count into `resolved` keeps a complete
	// verdict complete (the seen-collapse is a dedup, not a truncation) and
	// keeps the cap check honest (the full set is still accounted for).
	seenCollapsed := 0
	if resp.SeenElsewhere != nil {
		seenCollapsed = resp.SeenElsewhere.Count
	}
	// total_affected is the engine's count of the caller union PLUS the
	// composition rows it had not already visited (engine.go:335), so the
	// composers shown here are inside the denomination and must be counted as
	// resolved. The comment that stood here claimed the compose group was "the
	// SAME caller IDs re-classified by edge kind"; that was measured false on
	// two seats (dolt 49 of 49 composers disjoint from the callers, consul 33 of
	// 33), and believing it reported rows sitting in the payload as `hidden` -
	// dolt 162 where 113 were truly absent. Dedup by symbol name so the count
	// stays honest if the groups ever DO overlap, which is what keeps "complete"
	// from masking a caller the tier cap or a trim dropped.
	// A holder left out because a view row names it is on the page all the same.
	enumerated := countDistinctEnumerated(resp) + seenCollapsed + resp.repeatedHolders
	hidden := totalAffected - enumerated
	if hidden < 0 {
		hidden = 0
	}
	// The enumerated direct_callers are capped at directEnumCap; the by-area
	// map carries the full tier-1 direct count. If more direct callers exist
	// than were enumerated (or collapsed as already-seen), the response is
	// partial even when total_affected happens to match.
	capped := sumAreas(resp.DirectCallersByArea) > len(resp.DirectCallers)+seenCollapsed
	if resp.BeyondMaxHops > 0 {
		return &Completeness{Verdict: "partial", Resolved: enumerated, Hidden: hidden, Advice: beyondAdvice(resp) + retainedAdvice(resp)}
	}
	if hidden > 0 || capped {
		return &Completeness{
			Verdict:  "partial",
			Resolved: enumerated,
			Hidden:   hidden,
			Advice: "Partial: total_affected is the true count. Narrow with a direction or query a specific name for the rest." +
				retainedAdvice(resp),
		}
	}
	return &Completeness{
		Verdict:  "complete",
		Resolved: enumerated,
		Advice: "Complete resolvable dependent set - act on it, do not re-grep. Dynamic-dispatch residual, if any, is in index_caveat." +
			retainedAdvice(resp),
	}
}

// countDistinctEnumerated counts the unique symbols this response actually
// hands over across the groups that live inside total_affected's denomination:
// the caller union and the composition rows. The retention ring is excluded on
// purpose - the engine never folds it into total_affected (engine.go:222), so
// counting it here would push `resolved` past its own denominator. What the
// ring needs instead is to be SAID, which is retainedAdvice's job.
// Only named rows can be deduped: an unnamed row cannot be shown to be the
// same symbol as another, so each counts once rather than collapsing the group.
func countDistinctEnumerated(resp *BlastResponse) int {
	seen := make(map[string]struct{}, len(resp.DirectCallers)+len(resp.IndirectCallers)+len(resp.AffectedViaComposition))
	unnamed := 0
	add := func(name string) {
		if name == "" {
			unnamed++
			return
		}
		seen[name] = struct{}{}
	}
	for _, c := range resp.DirectCallers {
		add(c.Symbol)
	}
	for _, c := range resp.IndirectCallers {
		add(c.Symbol)
	}
	for _, c := range resp.AffectedViaComposition {
		add(c.Symbol)
	}
	for _, names := range resp.IndirectRest {
		unnamed += len(names)
	}
	return len(seen) + unnamed
}

// beyondAdvice says the hop limit stopped the walk, and how to go on. A higher
// limit helps only while one answer keeps every caller: past that, the callers
// further up would take the place of the ones listed.
func beyondAdvice(resp *BlastResponse) string {
	stopped := fmt.Sprintf("Stopped at %d hops: at least %d more callers are one hop further, and total_affected counts neither them nor what calls them.", resp.maxHops, resp.BeyondMaxHops)
	if resp.capped {
		return stopped + " One answer cannot hold more: run sense_blast on the callers listed last for what is above them."
	}
	return fmt.Sprintf("%s Call again with max_hops: %d.", stopped, 10*resp.maxHops)
}

// retainedAdvice states what the caller-union verdict structurally cannot: the
// retention ring is not in total_affected, so "partial" says nothing about it
// and an agent reading only the verdict discounts the ring along with the rest.
// On the two go seats this defect was found on, 100% of the gold was in that
// ring - consul's was COMPLETE at 31 of 31 while the verdict read "partial,
// hidden 131", and the model went exploring for rows it was already holding.
// Says nothing when there is no ring, and nothing when the ring is PAGED: a
// trimmed ring is one whose rows are competing for the budget row by row (dolt
// saturates it exactly, 53 rows at 8000/8000), the page facts already ride
// retained_count/retained_next_offset, and retained_note already says "Not in
// total_affected" - so a sentence there buys nothing and costs holders. The
// first draft of this function did exactly that and pushed 2 rows off dolt's
// ring, one of them gold. Only the completeness claim is new information, and
// it is only sayable when the ring is whole.
func retainedAdvice(resp *BlastResponse) string {
	shown := len(resp.RetainedViaInterfaces)
	if shown == 0 || resp.RetainedNextOffset > 0 || resp.RetainedOffset > 0 {
		return ""
	}
	return fmt.Sprintf(" retained_via_interfaces holds %d more, complete and not counted above -"+
		" act on those rows, do not re-derive them.", shown)
}

// BuildDiffBlastResponse assembles one BlastResponse from many
// blast.Result inputs — the "diff blast" shape where the subject
// is a set of modified symbols rather than a single one. Dedup is
// by caller symbol id (a caller affected by two modified symbols
// still counts once) and by test file path. Risk aggregates to
// the max tier observed across inputs — the classifier is
// deliberately conservative at the diff level: "any high is the
// answer is high."
//
// The subject line becomes "diff:<ref>" so a consumer reading the
// `symbol` field can tell it apart from a symbol-form response.
// The documented schema's BlastResponse does not define a separate
// diff shape; reusing the same response type keeps 01-05's MCP
// surface one tool, one response.
func BuildDiffBlastResponse(ctx context.Context, ref string, results []blast.Result, files FileLookup, snippets *SnippetReader) BlastResponse {
	return BuildDiffBlastResponseSeen(ctx, ref, results, files, snippets, nil)
}

// BuildDiffBlastResponseSeen is BuildDiffBlastResponse plus per-session
// deduplication: a direct caller whose id satisfies seen is collapsed into
// seen_elsewhere instead of being enumerated. total_affected still counts the
// full deduplicated caller union, so the radius is unchanged.
func BuildDiffBlastResponseSeen(ctx context.Context, ref string, results []blast.Result, files FileLookup, snippets *SnippetReader, seen SeenFunc) BlastResponse {
	resp := BlastResponse{
		Symbol: "diff:" + ref,
	}

	directSeen := map[int64]struct{}{}
	indirectSeen := map[int64]struct{}{}
	testsSeen := map[string]struct{}{}
	risk := blast.RiskLow
	totalEdges := 0
	directTotal := 0
	seenCount := 0
	var seenFiles []string

	for _, r := range results {
		totalEdges += r.EdgesTraversed
		if riskRank(r.Risk) > riskRank(risk) {
			risk = r.Risk
		}
		for _, c := range r.DirectCallers {
			if _, ok := directSeen[c.ID]; ok {
				continue
			}
			directSeen[c.ID] = struct{}{}
			// Count every unique direct caller toward the radius BEFORE the
			// seen-collapse, then collapse the ones the session already holds.
			directTotal++
			var file string
			if path, ok := files(c.FileID); ok {
				file = path
			}
			if seen.seen(c.ID) {
				seenCount++
				seenFiles = append(seenFiles, file)
				continue
			}
			resp.DirectCallers = append(resp.DirectCallers, BlastCaller{
				Symbol:    qualifiedOrName(c),
				File:      file,
				LineStart: c.LineStart,
				LineEnd:   c.LineEnd,
				Ref:       FormatRef(file, c.LineStart),
				CallSite:  snippets.ReadBlastEdgeSite(ctx, c.ID, r.DirectEdgeSites, files),
			})
		}
		for _, hop := range r.IndirectCallers {
			if _, ok := indirectSeen[hop.Symbol.ID]; ok {
				continue
			}
			indirectSeen[hop.Symbol.ID] = struct{}{}
			var file string
			if path, ok := files(hop.Symbol.FileID); ok {
				file = path
			}
			resp.IndirectCallers = append(resp.IndirectCallers, BlastIndirect{
				Symbol:    qualifiedOrName(hop.Symbol),
				Via:       qualifiedOrName(hop.Via),
				Hops:      hop.Hops,
				LineStart: hop.Symbol.LineStart,
				LineEnd:   hop.Symbol.LineEnd,
				Ref:       FormatRef(file, hop.Symbol.LineStart),
			})
		}
		for _, t := range r.AffectedTests {
			if _, ok := testsSeen[t]; ok {
				continue
			}
			testsSeen[t] = struct{}{}
			resp.AffectedTests = append(resp.AffectedTests, t)
		}
	}

	if seenCount > 0 {
		resp.SeenElsewhere = &SeenSummary{
			Count: seenCount,
			Note: fmt.Sprintf("%d of %d direct callers were already returned by an earlier sense_graph/sense_blast call in this session; only new callers are listed.",
				seenCount, directTotal),
		}
	}

	resp.Risk = risk
	resp.TestsAffectedCount = len(resp.AffectedTests)
	// directTotal, not the post-collapse enumeration length, so total_affected
	// and the risk-factor count report the full deduplicated radius.
	resp.TotalAffected = directTotal + len(resp.IndirectCallers)
	resp.AffectedSymbols = resp.TotalAffected
	resp.GraphEdgesTraversed = totalEdges
	resp.Note = "affected_symbols counts unique symbols in the blast radius — not source-level references or graph edges traversed. total_affected is an alias for affected_symbols."
	resp.RiskFactors = []string{
		fmt.Sprintf("%d modified symbols; %d direct callers", len(results), directTotal),
	}

	segmentBlastCallers(&resp)

	uniqueFiles := countUniqueBlastFiles(resp, seenFiles...)
	resp.AffectedFiles = uniqueFiles
	resp.SenseMetrics = BlastMetrics{
		SymbolsTraversed:          len(results) + directTotal + len(resp.IndirectCallers),
		EstimatedFileReadsAvoided: uniqueFiles,
		EstimatedTokensSaved:      uniqueFiles * AvgTokensPerFile,
	}
	return resp
}

// rankedCaller pairs a tier-1 direct caller's wire entry with the keys
// that drive area-stratified enumeration: area groups callers into
// subsystems, conf/fan/id pick the exemplar within an area (fan is the
// caller's in-degree, see blast.Result.CallerFan, so a fan-carrier the
// agent can pivot to outranks equal-confidence leaf callers).
type rankedCaller struct {
	entry BlastCaller
	area  string
	id    int64
	conf  float64
	fan   int
}

// areaOf returns the subsystem key for a file — its parent directory,
// the same key addArea tallies. An unresolved file falls under ".".
func areaOf(file string) string {
	if file == "" {
		return "."
	}
	return path.Dir(file)
}

// enumerateByArea selects up to cap direct callers breadth-first across
// areas. Each area contributes its best exemplar before any area
// contributes a second, so a small scattered area (lib/email) surfaces a
// citable exemplar instead of being crowded out by a big low-ID area.
// Areas are visited by descending member count, tiebreak area-name ASC;
// within an area the exemplar order is the existing signal (confidence
// DESC, then in-degree DESC, then ID ASC). The returned slice puts production callers before
// test-file callers; within each class it stays area-clustered in that
// same visitation order (a mixed prod/test area appears in both classes).
// Selection and order are deterministic across builds.
//
// When the callers span MORE areas than limit, round-robin seats one per
// area, so the most-populated limit areas each get an exemplar and the
// smaller tail is represented only in direct_callers_by_area — summarised,
// never hidden (see TestBuildBlastResponseMoreAreasThanCap). Descending
// count means a bigger (more-affected) subsystem is never dropped for a
// one-off; the long tail loses its inline exemplar but keeps its true
// count in by_area, which is what makes that tradeoff acceptable.
func enumerateByArea(callers []rankedCaller, limit int) []BlastCaller {
	if len(callers) == 0 || limit <= 0 {
		return nil
	}

	// Bucket by area, then rank within each bucket by the existing signal.
	buckets := map[string][]rankedCaller{}
	for _, rc := range callers {
		buckets[rc.area] = append(buckets[rc.area], rc)
	}
	areas := make([]string, 0, len(buckets))
	for area, b := range buckets {
		sort.SliceStable(b, func(i, j int) bool {
			if b[i].conf != b[j].conf {
				return b[i].conf > b[j].conf
			}
			if b[i].fan != b[j].fan {
				return b[i].fan > b[j].fan
			}
			return b[i].id < b[j].id
		})
		buckets[area] = b
		areas = append(areas, area)
	}
	// Deterministic area visitation: most-populated first (its breadth is
	// most worth sampling), tiebreak by area name so two equal-count areas
	// always order the same way.
	sort.SliceStable(areas, func(i, j int) bool {
		if len(buckets[areas[i]]) != len(buckets[areas[j]]) {
			return len(buckets[areas[i]]) > len(buckets[areas[j]])
		}
		return areas[i] < areas[j]
	})

	// Round-robin: rank r takes the r-th exemplar from every area in turn,
	// so each area surfaces its best before any surfaces a second. Stop at
	// cap. Areas that received a slot in this pass are emitted
	// area-clustered (in visitation order) so the reader groups them by
	// subsystem; the round-robin only decides WHICH callers are chosen.
	chosen := map[string][]BlastCaller{}
	picked := 0
	for rank := 0; picked < limit; rank++ {
		progressed := false
		for _, area := range areas {
			b := buckets[area]
			if rank >= len(b) {
				continue
			}
			progressed = true
			chosen[area] = append(chosen[area], b[rank].entry)
			picked++
			if picked >= limit {
				break
			}
		}
		if !progressed {
			break // every area exhausted
		}
	}

	out := make([]BlastCaller, 0, picked)
	for _, area := range areas {
		out = append(out, chosen[area]...)
	}
	// Production callers before test-file callers, so the head of the list
	// is the impact signal, not test noise. Stable, so the area-clustered
	// order above is preserved within each class. Selection at the enum cap
	// is untouched; downstream, ApplyBlastBudget tail-trims direct_callers,
	// so under budget pressure test callers are now shed first — deliberate,
	// the impact signal survives trimming (pinned by the budget-trim test).
	sort.SliceStable(out, func(i, j int) bool {
		return !IsTestPath(out[i].File) && IsTestPath(out[j].File)
	})
	return out
}

// addArea increments the by-area tally for a caller's file directory.
// The area is the file's parent directory — coarse enough to name a
// subsystem (app/models, app/jobs) yet fine enough to distinguish them.
// A file at the repo root, or a caller with no resolved file, falls under
// ".". The map is lazily allocated so a zero-caller blast omits the field.
func addArea(m *map[string]int, file string) {
	if *m == nil {
		*m = make(map[string]int)
	}
	(*m)[areaOf(file)]++
}

// sumAreas totals the by-area direct-caller tally — the true tier-1
// direct count, even when direct_callers enumerates only the top slice.
func sumAreas(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

// countUniqueBlastFiles counts the distinct files across the enumerated
// direct callers, the affected_* edge-kind groups and affected tests, plus
// any extra paths supplied. The edge-kind groups count because a radius made
// only of subclasses would otherwise report 0 files beside the files it
// names (vscode Action2: 74 subclass files, affected_files 0). The extra
// paths carry the files of callers collapsed by the seen-dedup, so
// affected_files reports the same magnitude whether or not a caller was
// already returned earlier this session.
func countUniqueBlastFiles(resp BlastResponse, extra ...string) int {
	seen := map[string]struct{}{}
	for _, group := range [][]BlastCaller{resp.DirectCallers, resp.AffectedSubclasses, resp.AffectedViaComposition, resp.AffectedViaIncludes} {
		for _, c := range group {
			if c.File != "" {
				seen[c.File] = struct{}{}
			}
		}
	}
	for _, t := range resp.AffectedTests {
		seen[t] = struct{}{}
	}
	for _, f := range extra {
		if f != "" {
			seen[f] = struct{}{}
		}
	}
	return len(seen)
}

// riskRank orders the three classifier tiers so BuildDiffBlastResponse
// can take max(perSubjectRisks). Tier names reference the blast
// package's exported constants so the vocabulary has one source of
// truth — a rename there is a compiler error here. Unknown strings
// rank 0 (below low) so a missing Risk field does not silently
// shadow a legitimate "low" aggregate.
func riskRank(r string) int {
	switch r {
	case blast.RiskHigh:
		return 3
	case blast.RiskMedium:
		return 2
	case blast.RiskLow:
		return 1
	}
	return 0
}

// segmentBlastCallers counts production vs test affected symbols
// across all caller lists and sets the summary fields.
func segmentBlastCallers(resp *BlastResponse) {
	var prod, test int
	for _, c := range resp.DirectCallers {
		if IsTestPath(c.File) {
			test++
		} else {
			prod++
		}
	}
	prod += len(resp.IndirectCallers)
	for _, c := range resp.AffectedSubclasses {
		if IsTestPath(c.File) {
			test++
		} else {
			prod++
		}
	}
	for _, c := range resp.AffectedViaComposition {
		if IsTestPath(c.File) {
			test++
		} else {
			prod++
		}
	}
	for _, c := range resp.AffectedViaIncludes {
		if IsTestPath(c.File) {
			test++
		} else {
			prod++
		}
	}
	test += len(resp.AffectedTests)
	resp.ProductionAffected = prod
	resp.TestAffected = test
}
