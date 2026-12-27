package mcpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/luuuc/sense/internal/blast"
	"github.com/luuuc/sense/internal/cli"
	"github.com/luuuc/sense/internal/mcpio"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/search"
)

func (h *handlers) handleBlast(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	symbol := req.GetString("symbol", "")
	diff := req.GetString("diff", "")
	fileHint := req.GetString("file", "")

	if symbol == "" && diff == "" {
		return mcp.NewToolResultError("sense_blast: pass either 'symbol' or 'diff'"), nil
	}
	if symbol != "" && diff != "" {
		return mcp.NewToolResultError("sense_blast: pass either 'symbol' or 'diff', not both"), nil
	}

	maxHops := req.GetInt("max_hops", h.defaults.BlastMaxHops)
	minConfidence := req.GetFloat("min_confidence", h.defaults.BlastMinConfidence)
	includeTests := req.GetBool("include_tests", true)

	// A negative offset is a caller mistake, not a request to page backwards:
	// clamp to the first page rather than error, so the agent gets the ring
	// instead of a round trip spent on argument validation.
	offset := max(req.GetInt("offset", 0), 0)

	opts := blast.Options{
		MaxHops:        maxHops,
		MinConfidence:  minConfidence,
		MaxResults:     h.defaults.BlastResultCap,
		IncludeTests:   includeTests,
		RetainedOffset: offset,
	}

	contextLines := req.GetInt("context_lines", mcpio.DefaultContextLines)
	snippets := mcpio.NewSnippetReader(h.dir, contextLines)

	var resp mcpio.BlastResponse

	if diff != "" {
		resp2, err := h.blastDiff(ctx, diff, opts, snippets)
		if err != nil {
			return nil, err
		}
		resp = resp2
	} else {
		resp2, err := h.blastSymbol(ctx, symbol, fileHint, opts, snippets)
		if err != nil {
			if re, ok := err.(*resolveError); ok {
				return re.result, nil
			}
			if toolErr, ok := err.(*toolError); ok {
				return mcp.NewToolResultError(toolErr.msg), nil
			}
			return nil, err
		}
		resp = resp2
	}

	blastArgs := symbol
	if diff != "" {
		blastArgs = diff
	}
	resp.CoverageNote = "Follows static call edges — does not trace reflection, runtime plugins, or cross-repo consumers"

	h.tracker.Record("sense_blast", blastArgs,
		resp.SenseMetrics.EstimatedFileReadsAvoided, resp.SenseMetrics.EstimatedTokensSaved, false)

	freshness := computeFreshness(ctx, h.db, h.staleFiles())
	resp.Freshness = freshness
	resp.NextSteps = blastHints(resp)

	// Keep the response within the MCP token budget — trims enumerated
	// lists while preserving the summary counts. Runs last so hints and
	// metrics still reflect the full radius.
	mcpio.ApplyBlastBudget(&resp, h.defaults.BlastTokenBudget)

	out, err := mcpio.MarshalBlastCompact(resp)
	if err != nil {
		return nil, fmt.Errorf("sense_blast: marshal: %w", err)
	}
	return mcp.NewToolResultText(string(out)), nil
}

func blastHints(resp mcpio.BlastResponse) []mcpio.NextStep {
	var hints []mcpio.NextStep

	// The old risk="high" hint ("check conventions before changing", 69 of 605
	// issuances) only restated the `risk` field already in the payload and
	// routed the model to sense_conventions, the least-followed tool. Dropped:
	// a hint that names something already in the response is noise.

	// This one stays: an EMPTY affected-tests list on a symbol with real reach
	// is a gap the model can easily read as "nothing to update" rather than
	// "tests may reach it dynamically - go look". It names an absence and an
	// action, not a restatement.
	if resp.TestsAffectedCount == 0 && len(resp.AffectedTests) == 0 && resp.TotalAffected > 0 {
		hints = append(hints, mcpio.NextStep{
			Tool:   "sense_search",
			Args:   map[string]any{"query": resp.Symbol + " test"},
			Reason: "affected symbols have no test coverage — search for related tests",
		})
	}

	if len(hints) > mcpio.MaxNextSteps {
		hints = hints[:mcpio.MaxNextSteps]
	}
	return hints
}

// ---------------------------------------------------------------
// Symbol resolution (shared by sense_graph and sense_blast)
// ---------------------------------------------------------------

type toolError struct{ msg string }

func (e *toolError) Error() string { return e.msg }

type resolveError struct{ result *mcp.CallToolResult }

func (e *resolveError) Error() string { return "resolve: unresolved symbol" }

// disambiguationCap limits the number of candidates in a disambiguation
// response. Enough for the LLM to pick without overwhelming the context.
const disambiguationCap = 10

// resolveSymbol resolves a symbol string to the single matching symbol.
// When the symbol is not found, ambiguous, or only fuzzy-matched, it
// returns a resolveError whose result field carries a pre-built
// *mcp.CallToolResult with structured JSON for the LLM.
//
// A non-empty fileHint is a hard constraint, applied inside each tier
// of the cascade (the CLI's --file flag rides the same LookupInFile
// path): a lower-tier match in the pinned file beats a higher-tier
// match elsewhere. When no tier matches the file, the error names the
// constraint and lists where the symbol does resolve — it never falls
// back to a conflicting cross-file winner.
func (h *handlers) resolveSymbol(ctx context.Context, tool, symbol, fileHint string) (resolved, error) {
	if fileHint != "" {
		matches, err := cli.LookupInFile(ctx, h.db, symbol, fileHint)
		if err != nil {
			return resolved{}, fmt.Errorf("%s: lookup: %w", tool, err)
		}
		if len(matches) == 0 {
			return resolved{}, &resolveError{h.notFoundInFileResult(ctx, tool, symbol, fileHint)}
		}
		return h.pickResolved(ctx, symbol, matches)
	}

	matches, err := cli.Lookup(ctx, h.db, symbol)
	if err != nil {
		return resolved{}, fmt.Errorf("%s: lookup: %w", tool, err)
	}
	if len(matches) == 0 {
		return resolved{}, &resolveError{h.notFoundResult(ctx, symbol)}
	}
	return h.pickResolved(ctx, symbol, matches)
}

// pickResolved reduces a non-empty match list to a single resolved
// match, or a resolveError carrying the suggestion/disambiguation
// result. Shared by the plain and file-constrained resolution paths.
func (h *handlers) pickResolved(ctx context.Context, symbol string, matches []cli.Match) (resolved, error) {
	if len(matches) == 1 && matches[0].Resolution != cli.ResFuzzy {
		return resolved{Match: matches[0]}, nil
	}

	if matches[0].Resolution == cli.ResFuzzy {
		return resolved{}, &resolveError{suggestionsResult(symbol, matches)}
	}

	if winner, ok := h.dominantMatch(ctx, matches); ok {
		return winner, nil
	}

	return resolved{}, &resolveError{h.disambiguationResult(ctx, symbol, matches)}
}

// resolved is the symbol an answer is about, and the others of that name.
type resolved struct {
	cli.Match
	others []string
}

// rankedMatch is a match with the number of edges it has.
type rankedMatch struct {
	match cli.Match
	edges int
}

func (r rankedMatch) String() string {
	return fmt.Sprintf("%s (%d edges, %s) %s:%d", r.match.Qualified, r.edges, r.match.Kind, r.match.File, r.match.LineStart)
}

// rankMatches orders matches by their number of edges, the most first. When
// the counts cannot be read it returns them unranked, with the error.
func (h *handlers) rankMatches(ctx context.Context, matches []cli.Match) ([]rankedMatch, error) {
	ids := make([]int64, len(matches))
	for i := range matches {
		ids[i] = matches[i].ID
	}
	counts, err := cli.EdgeCounts(ctx, h.db, ids)
	items := make([]rankedMatch, len(matches))
	for i, m := range matches {
		items[i] = rankedMatch{match: m, edges: counts[m.ID]}
	}
	slices.SortStableFunc(items, func(a, b rankedMatch) int {
		return cmp.Or(b.edges-a.edges, strings.Compare(a.match.Qualified, b.match.Qualified))
	})
	return items, err
}

// otherMatchesCap limits the other symbols of the name that an answer lists.
const otherMatchesCap = 3

// dominantMatch returns the match with overwhelmingly more edges than all
// others: at least 5, and 5 times the runner-up's. A runner-up with a real
// number of its own (over 2) is only passed over when it has the same full
// name, a Java class and its TypeScript copy: no longer name tells those
// apart, and being asked which one costs the agent a call. The answer names
// the others.
func (h *handlers) dominantMatch(ctx context.Context, matches []cli.Match) (resolved, bool) {
	items, err := h.rankMatches(ctx, matches)
	if err != nil || len(items) < 2 {
		return resolved{}, false
	}
	top, runnerUp := items[0], items[1]
	sameName := !slices.ContainsFunc(items, func(r rankedMatch) bool { return r.match.Qualified != top.match.Qualified })
	if top.edges < 5 || top.edges < runnerUp.edges*5 || runnerUp.edges > 2 && !sameName {
		return resolved{}, false
	}
	won := resolved{Match: top.match}
	for _, r := range items[1:min(len(items), otherMatchesCap+1)] {
		won.others = append(won.others, r.String())
	}
	if more := len(items) - 1 - len(won.others); more > 0 {
		won.others = append(won.others, fmt.Sprintf("and %d more", more))
	}
	return won, true
}

// notFoundSteeringCap bounds the nearest-candidate list attached to a
// not-found response. Three is enough to steer a retry; more reads
// like a search result and belongs in sense_search itself.
const notFoundSteeringCap = 3

// notFoundResult reports a symbol no lookup tier matched, steering the
// agent instead of dead-ending: the nearest indexed candidates from the
// search engine plus a next_steps pointer at sense_search. The "error"
// key stays "symbol not found" — agents may key on it.
func (h *handlers) notFoundResult(ctx context.Context, symbol string) *mcp.CallToolResult {
	resp := map[string]any{
		"error": "symbol not found",
		"query": symbol,
	}
	if candidates := h.nearestCandidates(ctx, symbol); len(candidates) > 0 {
		resp["candidates"] = candidates
	}
	resp["next_steps"] = []mcpio.NextStep{{
		Tool:   "sense_search",
		Args:   map[string]any{"query": symbol},
		Reason: "no indexed symbol has this name — search ranks the nearest matches (a renamed or removed symbol's successor usually surfaces here)",
	}}
	out, _ := json.MarshalIndent(resp, "", "  ")
	return mcp.NewToolResultError(string(out))
}

// nearestCandidates asks the search engine for the closest indexed
// symbols to a name no lookup tier matched. Best-effort: any failure
// degrades to no candidates, keeping the not-found shape well-formed
// on an empty or engine-less index.
func (h *handlers) nearestCandidates(ctx context.Context, symbol string) []string {
	if h.search == nil {
		return nil
	}
	results, _, err := h.search.Search(ctx, search.Options{
		Query: symbol,
		Limit: notFoundSteeringCap,
		Mode:  search.ModeHybrid,
	})
	if err != nil || len(results) == 0 {
		return nil
	}

	fileIDs := make([]int64, len(results))
	for i, r := range results {
		fileIDs[i] = r.FileID
	}
	pathByID, err := cli.LoadFilePaths(ctx, h.db, fileIDs)
	if err != nil {
		// A candidate without its path would render as "Foo (kind) :12" —
		// a malformed location. No candidates beats dishonest ones.
		return nil
	}

	candidates := make([]string, len(results))
	for i, r := range results {
		candidates[i] = fmt.Sprintf("%s (%s) %s:%d", r.Qualified, r.Kind, pathByID[r.FileID], r.LineStart)
	}
	return candidates
}

// notFoundInFileResult reports that no lookup tier matched the symbol
// inside the pinned file. When the symbol resolves elsewhere, the
// cross-file matches ride along under "elsewhere" (exact tiers only —
// fuzzy near-misses are suggestions, not locations) so the agent sees
// the conflict instead of a wrong graph, and next_steps names the
// retry. When it resolves nowhere, the nearest indexed candidates take
// elsewhere's place, same as the plain not-found. The unconstrained
// lookup is best-effort: a failure only degrades enrichment of an
// error payload whose primary fact is already established.
func (h *handlers) notFoundInFileResult(ctx context.Context, tool, symbol, fileHint string) *mcp.CallToolResult {
	resp := map[string]any{
		"error": "symbol not found in file",
		"query": symbol,
		"file":  fileHint,
	}

	matches, err := cli.Lookup(ctx, h.db, symbol)
	if err == nil && len(matches) > 0 && matches[0].Resolution != cli.ResFuzzy {
		limit := min(len(matches), notFoundSteeringCap)
		elsewhere := make([]string, limit)
		for i := range elsewhere {
			m := matches[i]
			elsewhere[i] = fmt.Sprintf("%s (%s) %s:%d", m.Qualified, m.Kind, m.File, m.LineStart)
		}
		resp["elsewhere"] = elsewhere
		resp["next_steps"] = []mcpio.NextStep{{
			Tool:   tool,
			Args:   map[string]any{"symbol": symbol, "file": matches[0].File},
			Reason: "the symbol exists outside the pinned file — retry with the file it actually lives in (see elsewhere), or drop `file`",
		}}
	} else {
		if candidates := h.nearestCandidates(ctx, symbol); len(candidates) > 0 {
			resp["candidates"] = candidates
		}
		resp["next_steps"] = []mcpio.NextStep{{
			Tool:   "sense_search",
			Args:   map[string]any{"query": symbol},
			Reason: "no indexed symbol has this name in any file — search ranks the nearest matches",
		}}
	}

	out, _ := json.MarshalIndent(resp, "", "  ")
	return mcp.NewToolResultError(string(out))
}

func suggestionsResult(symbol string, matches []cli.Match) *mcp.CallToolResult {
	suggestions := make([]string, 0, len(matches))
	for _, m := range matches {
		if m.Qualified != m.Name {
			suggestions = append(suggestions, fmt.Sprintf("%s (%s)", m.Qualified, m.Kind))
		} else {
			suggestions = append(suggestions, fmt.Sprintf("%s (%s) %s", m.Name, m.Kind, m.File))
		}
	}
	resp := map[string]any{
		"error":       "symbol not found",
		"query":       symbol,
		"suggestions": suggestions,
	}
	out, _ := json.MarshalIndent(resp, "", "  ")
	return mcp.NewToolResultText(string(out))
}

func (h *handlers) disambiguationResult(ctx context.Context, symbol string, matches []cli.Match) *mcp.CallToolResult {
	items, err := h.rankMatches(ctx, matches)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sense: edge count query failed: %v\n", err)
	}
	topMatches := make([]string, min(disambiguationCap, len(items)))
	for i := range topMatches {
		topMatches[i] = items[i].String()
	}

	hint := ""
	if len(topMatches) > 0 {
		// Always steer to the `file` parameter: it disambiguates by path
		// substring and works even when the candidates share a qualified
		// name (a re-opened class) or span languages (a Ruby model vs a JS
		// component). A bare qualified-name retry fails in those cases.
		hint = fmt.Sprintf("Multiple symbols named %q exist — retry this tool with the `file` parameter set to the path of the one you want, e.g. file: %q (see top_matches for the paths)",
			symbol, items[0].match.File)
	}

	resp := map[string]any{
		"ambiguous":   true,
		"query":       symbol,
		"matches":     len(matches),
		"resolution":  string(matches[0].Resolution),
		"top_matches": topMatches,
		"hint":        hint,
	}
	out, _ := json.MarshalIndent(resp, "", "  ")
	return mcp.NewToolResultText(string(out))
}

func (h *handlers) blastSymbol(ctx context.Context, symbol, fileHint string, opts blast.Options, snippets *mcpio.SnippetReader) (mcpio.BlastResponse, error) {
	match, err := h.resolveSymbol(ctx, "sense_blast", symbol, fileHint)
	if err != nil {
		return mcpio.BlastResponse{}, err
	}

	siblingIDs, err := blast.SiblingSymbolIDs(ctx, h.db, match.ID)
	if err != nil {
		siblingIDs = []int64{match.ID}
	}

	blastResult, err := blast.Compute(ctx, h.db, siblingIDs, opts)
	if err != nil {
		return mcpio.BlastResponse{}, fmt.Errorf("sense_blast: compute: %w", err)
	}

	if err := blast.RollupParents(ctx, h.db, &blastResult); err != nil {
		return mcpio.BlastResponse{}, fmt.Errorf("sense_blast: rollup parents: %w", err)
	}

	fileIDs := cli.CollectBlastFileIDs(blastResult)
	pathByID, err := cli.LoadFilePaths(ctx, h.db, fileIDs)
	if err != nil {
		return mcpio.BlastResponse{}, fmt.Errorf("sense_blast: load file paths: %w", err)
	}
	lookup := func(id int64) (string, bool) {
		p, ok := pathByID[id]
		return p, ok
	}

	resp := mcpio.BuildBlastResponseSeen(ctx, blastResult, lookup, snippets, h.seenPredicate())
	// Symmetry: record every direct caller so a later sense_graph/sense_blast
	// dedups against this blast, exactly as graph records its edge targets.
	h.markSeen(directCallerIDs(blastResult.DirectCallers))
	resp.OtherMatches = match.others
	return resp, nil
}

// directCallerIDs extracts the symbol ids of a blast result's direct callers,
// the set marked seen after a blast so later calls can dedup against it.
func directCallerIDs(callers []model.Symbol) []int64 {
	ids := make([]int64, len(callers))
	for i, c := range callers {
		ids[i] = c.ID
	}
	return ids
}

func (h *handlers) blastDiff(ctx context.Context, ref string, opts blast.Options, snippets *mcpio.SnippetReader) (mcpio.BlastResponse, error) {
	hunks, err := cli.GitDiffHunks(ctx, h.dir, ref)
	if err != nil {
		return mcpio.BlastResponse{}, fmt.Errorf("sense_blast: %w", err)
	}

	symbolIDs, err := cli.SymbolsInChangedLines(ctx, h.db, hunks)
	if err != nil {
		return mcpio.BlastResponse{}, fmt.Errorf("sense_blast: %w", err)
	}

	results := make([]blast.Result, 0, len(symbolIDs))
	for _, sid := range symbolIDs {
		r, err := blast.Compute(ctx, h.db, []int64{sid}, opts)
		if err != nil {
			return mcpio.BlastResponse{}, fmt.Errorf("sense_blast: %w", err)
		}
		if err := blast.RollupParents(ctx, h.db, &r); err != nil {
			return mcpio.BlastResponse{}, fmt.Errorf("sense_blast: rollup parents: %w", err)
		}
		results = append(results, r)
	}

	fileIDs := cli.CollectDiffFileIDs(results)
	pathByID, err := cli.LoadFilePaths(ctx, h.db, fileIDs)
	if err != nil {
		return mcpio.BlastResponse{}, fmt.Errorf("sense_blast: %w", err)
	}
	lookup := func(id int64) (string, bool) {
		p, ok := pathByID[id]
		return p, ok
	}

	resp := mcpio.BuildDiffBlastResponseSeen(ctx, ref, results, lookup, snippets, h.seenPredicate())
	for _, r := range results {
		h.markSeen(directCallerIDs(r.DirectCallers))
	}
	return resp, nil
}
