package sqlite

import (
	"context"
	"fmt"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// ReadSymbolGraph performs a multi-hop BFS from the given symbol.
// Depth 1 behaves identically to ReadSymbol. At depth 2+, the BFS
// expands the frontier in the requested direction, deduplicating
// against already-visited nodes. MaxPerHop caps new symbols per hop;
// zero means unlimited.
func (a *Adapter) ReadSymbolGraph(ctx context.Context, id int64, depth int, direction model.Direction, maxPerHop int) (*model.GraphResult, error) {
	root, err := a.ReadSymbol(ctx, id)
	if err != nil {
		return nil, err
	}
	result := &model.GraphResult{Root: *root}
	if err := a.foldRootMembers(ctx, &result.Root, direction); err != nil {
		return nil, err
	}
	if err := a.WalkGraph(ctx, result, GraphWalk{Depth: depth, Direction: direction, MaxPerHop: maxPerHop}); err != nil {
		return nil, err
	}
	return result, nil
}

// GraphWalk says how to go on from a graph's root.
type GraphWalk struct {
	Depth     int
	Direction model.Direction
	MaxPerHop int // caps new symbols per hop; zero means unlimited
	// From are callers of the root that its own edges do not show.
	From []int64
	// Through returns further callers of the symbols a hop reached: those that
	// name another method, which runs one of these. Nil finds none. It is not
	// asked about a symbol that only a guess led to.
	Through func(ctx context.Context, reached []int64) ([]model.EdgeRef, error)
}

// guessBelow is the confidence under which an edge is a guess. It must match
// mcpio.GraphConfidenceFloor, under which sense_graph hides one.
const guessBelow = 0.5

// WalkGraph adds the layers from hop 2 to w.Depth to a graph that holds its
// root.
func (a *Adapter) WalkGraph(ctx context.Context, result *model.GraphResult, w GraphWalk) error {
	visited := map[int64]struct{}{result.Root.Symbol.ID: {}}
	frontier := graphFrontier(&result.Root, w.Direction, visited)
	for _, id := range w.From {
		if _, seen := visited[id]; !seen {
			visited[id] = struct{}{}
			frontier.add(id, true)
		}
	}
	for hop := 2; hop <= w.Depth && len(frontier.ids) > 0 && !result.Truncated; hop++ {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("graph depth: cancelled at hop %d: %w", hop, err)
		}
		next, err := a.expandGraphHop(ctx, hop, frontier, w, visited, result)
		if err != nil {
			return err
		}
		frontier = next
	}
	return nil
}

// graphFront is what a hop reached. sure holds the ids no guess led to.
type graphFront struct{ ids, sure []int64 }

func (f *graphFront) add(id int64, sure bool) {
	f.ids = append(f.ids, id)
	if sure {
		f.sure = append(f.sure, id)
	}
}

// foldRootMembers enriches the root symbol's edges with its members' callers
// and callees, in whichever directions the query asks for. For a container
// symbol a "who calls this" question is best answered by who calls the
// container's members, not only who names the type; the symmetric callee fold
// keeps "what does this class call" from reading as "depends on nothing".
func (a *Adapter) foldRootMembers(ctx context.Context, root *model.SymbolContext, direction model.Direction) error {
	if direction != model.DirectionCallees {
		if err := a.foldMemberCallers(ctx, root); err != nil {
			return err
		}
	}
	if direction != model.DirectionCallers {
		if err := a.foldMemberCallees(ctx, root); err != nil {
			return err
		}
	}
	return nil
}

// graphHop carries the mutable accumulator for expanding one BFS hop: the
// edges admitted this hop, the next frontier, how many new symbols have been
// taken against maxPerHop, and whether that cap truncated the hop. Grouping
// the hop's state into one value keeps the per-direction expand step a method
// rather than a closure that captures four locals.
type graphHop struct {
	layer     model.HopEdges
	next      graphFront
	maxPerHop int
	truncated bool
}

// capped reports whether this hop has reached its per-hop symbol cap. A
// non-positive cap means unlimited.
func (h *graphHop) capped() bool {
	return h.maxPerHop > 0 && len(h.next.ids) >= h.maxPerHop
}

// hasEdges reports whether the hop admitted any edge in either direction.
func (h *graphHop) hasEdges() bool {
	return len(h.layer.Inbound) > 0 || len(h.layer.Outbound) > 0
}

// expand loads adjacency for symID in one direction and admits expandable,
// unvisited edges into dest, recording each new target in the next frontier.
// It sets truncated and stops once maxPerHop new symbols have been taken.
func (h *graphHop) expand(ctx context.Context, a *Adapter, hop int, symID int64, outbound bool, dest *[]model.EdgeRef, visited map[int64]struct{}) error {
	refs, err := a.loadEdges(ctx, symID, outbound)
	if err != nil {
		return fmt.Errorf("graph depth hop %d: %w", hop, err)
	}
	h.admit(refs, dest, visited)
	return nil
}

// admit takes the edges to symbols not seen yet into dest, up to the cap.
func (h *graphHop) admit(refs []model.EdgeRef, dest *[]model.EdgeRef, visited map[int64]struct{}) {
	for _, e := range refs {
		if !expandableEdge(e, visited) {
			continue
		}
		visited[e.Target.ID] = struct{}{}
		*dest = append(*dest, e)
		h.next.add(e.Target.ID, e.Edge.Confidence >= guessBelow)
		if h.capped() {
			h.truncated = true
			return
		}
	}
}

// expandThrough admits the callers that reach the frontier under another name.
func (h *graphHop) expandThrough(ctx context.Context, hop int, reached []int64, w GraphWalk, visited map[int64]struct{}) error {
	if w.Through == nil || h.truncated || len(reached) == 0 {
		return nil
	}
	refs, err := w.Through(ctx, reached)
	if err != nil {
		return fmt.Errorf("graph depth hop %d: %w", hop, err)
	}
	h.admit(refs, &h.layer.Inbound, visited)
	return nil
}

// expandGraphHop expands one BFS hop: for every symbol in the frontier it loads
// adjacency in the requested directions, admits expandable edges into a new
// layer, and returns the next frontier. The cap is on new symbols admitted
// this hop; reaching the cap sets result.Truncated and stops the hop early.
func (a *Adapter) expandGraphHop(ctx context.Context, hop int, frontier graphFront, w GraphWalk, visited map[int64]struct{}, result *model.GraphResult) (graphFront, error) {
	h := &graphHop{maxPerHop: w.MaxPerHop}
	for _, symID := range frontier.ids {
		if err := ctx.Err(); err != nil {
			return graphFront{}, fmt.Errorf("graph depth: cancelled at hop %d: %w", hop, err)
		}
		if h.capped() {
			h.truncated = true
			break
		}
		if w.Direction != model.DirectionCallees {
			if err := h.expand(ctx, a, hop, symID, false, &h.layer.Inbound, visited); err != nil {
				return graphFront{}, err
			}
			if h.truncated {
				break
			}
		}
		if w.Direction != model.DirectionCallers {
			if err := h.expand(ctx, a, hop, symID, true, &h.layer.Outbound, visited); err != nil {
				return graphFront{}, err
			}
			if h.truncated {
				break
			}
		}
	}
	if err := h.expandThrough(ctx, hop, frontier.sure, w, visited); err != nil {
		return graphFront{}, err
	}
	if h.truncated {
		result.Truncated = true
	}
	if h.hasEdges() {
		result.Layers = append(result.Layers, h.layer)
	}
	return h.next, nil
}

// expandableEdge returns true if the edge should be followed during
// BFS — filters out zero-ID targets, temporal (co-change) edges, and
// already-visited nodes.
func expandableEdge(e model.EdgeRef, visited map[int64]struct{}) bool {
	if e.Target.ID == 0 || e.Edge.Kind == model.EdgeTemporal {
		return false
	}
	_, seen := visited[e.Target.ID]
	return !seen
}

// graphFrontier extracts the initial BFS frontier from the root's
// edges, filtered by direction. Discovered IDs are added to visited.
func graphFrontier(sc *model.SymbolContext, direction model.Direction, visited map[int64]struct{}) graphFront {
	var frontier graphFront
	if direction != model.DirectionCallees {
		for _, e := range sc.Inbound {
			if expandableEdge(e, visited) {
				visited[e.Target.ID] = struct{}{}
				frontier.add(e.Target.ID, e.Edge.Confidence >= guessBelow)
			}
		}
	}
	if direction != model.DirectionCallers {
		for _, e := range sc.Outbound {
			if expandableEdge(e, visited) {
				visited[e.Target.ID] = struct{}{}
				frontier.add(e.Target.ID, e.Edge.Confidence >= guessBelow)
			}
		}
	}
	return frontier
}

// isContainerExpandKind reports the symbol kinds whose member callers are
// folded into the symbol's own inbound edges by foldMemberCallers. Matches
// blast's child-expansion set: concrete types whose methods carry the real
// callers (modules/interfaces are excluded — their children are definitions,
// not usage).
func isContainerExpandKind(k model.SymbolKind) bool {
	return k == model.KindClass || k == model.KindType
}

// isUsageEdge reports whether an edge kind represents a symbol being used
// (called or referenced) rather than a structural relationship
// (inherits/composes/includes) or co-change noise (temporal).
func isUsageEdge(k model.EdgeKind) bool {
	return k == model.EdgeCalls || k == model.EdgeReferences
}

// memberFoldSufficientCallers is the floor at which a container's own
// usage callers count as sufficient evidence to skip the member-caller
// fold. Below it, the class-level caller set is treated as incidental
// rather than complete: a class whose consumers reach it through resolved
// methods (the PHP shape: laravelio Thread carried 1 class-level call
// edge against 66 method-level ones) may still collect one or two direct
// edges (a constructor call, a static create), and those must not hide
// every method-derived caller.
const memberFoldSufficientCallers = 3

// memberFoldDwarfRatio guards the suppression itself: even at the floor,
// a class-level caller set dwarfed by this many times more member-derived
// callers is not the complete answer (pelican Server: exactly 3 direct
// callers suppressed a fold hiding 28 method callers, a 9.3x gap that a
// ratio of 10 missed by two edges).
const memberFoldDwarfRatio = 5

// countUsageEdges counts above-floor usage edges: real call/reference
// signals, as opposed to structural edges or low-confidence resolution
// guesses. A synthetic counterpart (django-related:*, route:*, i18n:*, …)
// is declaration-site plumbing, not real usage, so it does not count.
func countUsageEdges(edges []model.EdgeRef) int {
	n := 0
	for _, e := range edges {
		if isUsageEdge(e.Edge.Kind) && e.Edge.Confidence >= extract.ConfidenceUnresolved &&
			!extract.IsSyntheticQualified(e.Target.Qualified) {
			n++
		}
	}
	return n
}

// hasUsageEdge reports whether edges contains at least one above-floor
// usage edge. Used by the callee fold path: against Outbound it means
// "has a real callee".
func hasUsageEdge(edges []model.EdgeRef) bool {
	return countUsageEdges(edges) > 0
}

// foldMemberCallers enriches a container symbol's inbound edges with the
// callers of its own members. Without it, "who calls Order" returns only the
// edges that name the type (references/inherits), missing every caller that
// goes through Order's methods. The container and its own members are
// excluded as callers so internal method-to-method calls don't masquerade as
// external usage; results are deduped against the existing inbound set.
func (a *Adapter) foldMemberCallers(ctx context.Context, sc *model.SymbolContext) error {
	if !isContainerExpandKind(sc.Symbol.Kind) {
		return nil
	}
	childIDs, err := a.childSymbolIDs(ctx, sc.Symbol.ID)
	if err != nil {
		return err
	}
	if len(childIDs) == 0 {
		return nil
	}
	exclude := make(map[int64]struct{}, len(childIDs)+1)
	exclude[sc.Symbol.ID] = struct{}{}
	for _, cid := range childIDs {
		exclude[cid] = struct{}{}
	}
	seen := make(map[int64]struct{}, len(sc.Inbound))
	for _, e := range sc.Inbound {
		seen[e.Target.ID] = struct{}{}
	}
	folded, err := a.collectMemberCallerEdges(ctx, childIDs, exclude, seen)
	if err != nil {
		return err
	}
	// Keep the precise class-level answer only when it is sufficient
	// evidence (at the floor) AND not dwarfed by the member-derived set;
	// a class-level list one tenth the size of what its methods carry is
	// incidental, not complete (pelican Server: 3 direct vs 28 folded).
	direct := countUsageEdges(sc.Inbound)
	if direct >= memberFoldSufficientCallers &&
		len(folded) < memberFoldDwarfRatio*direct {
		return nil
	}
	sc.Inbound = append(sc.Inbound, folded...)
	return nil
}

// collectMemberCallerEdges gathers the deduped inbound caller edges of the
// given member symbols, applying the same filters blast uses: temporal
// edges and low-confidence guesses (name-collision fallbacks stamped below
// the traversal floor) are dropped, excluded ids (the container and its
// own members) never count, and seen is updated so each caller appears
// once.
func (a *Adapter) collectMemberCallerEdges(ctx context.Context, childIDs []int64, exclude, seen map[int64]struct{}) ([]model.EdgeRef, error) {
	var folded []model.EdgeRef
	for _, cid := range childIDs {
		refs, err := a.loadEdges(ctx, cid, false)
		if err != nil {
			return nil, err
		}
		for _, e := range refs {
			if e.Target.ID == 0 || e.Edge.Kind == model.EdgeTemporal {
				continue
			}
			if e.Edge.Confidence < extract.ConfidenceUnresolved {
				continue
			}
			if _, skip := exclude[e.Target.ID]; skip {
				continue
			}
			if _, dup := seen[e.Target.ID]; dup {
				continue
			}
			seen[e.Target.ID] = struct{}{}
			folded = append(folded, e)
		}
	}
	return folded, nil
}

// foldMemberCallees enriches a container symbol's outbound edges with the
// callees of its own members. Without it, "what does PriceValue call" returns
// only the edges the type itself names (usually none), so calls renders as
// `[]` — read as "depends on nothing" when the class in fact reaches Money.new,
// money.format, and friends through its methods. Calls back into the container
// or its own siblings are excluded so internal method-to-method traffic doesn't
// masquerade as an external dependency; results are deduped by target against
// the existing outbound set and each other.
func (a *Adapter) foldMemberCallees(ctx context.Context, sc *model.SymbolContext) error {
	if !isContainerExpandKind(sc.Symbol.Kind) {
		return nil
	}
	// Only enrich when the container has no real callee of its own — the
	// "a class's dependencies look empty" case. A structural edge
	// (inherits/composes) or a low-confidence guess is not a real callee, so
	// those do not suppress enrichment.
	if hasUsageEdge(sc.Outbound) {
		return nil
	}
	childIDs, err := a.childSymbolIDs(ctx, sc.Symbol.ID)
	if err != nil {
		return err
	}
	if len(childIDs) == 0 {
		return nil
	}
	exclude := make(map[int64]struct{}, len(childIDs)+1)
	exclude[sc.Symbol.ID] = struct{}{}
	for _, cid := range childIDs {
		exclude[cid] = struct{}{}
	}
	seen := make(map[int64]struct{}, len(sc.Outbound))
	for _, e := range sc.Outbound {
		seen[e.Target.ID] = struct{}{}
	}
	for _, cid := range childIDs {
		refs, err := a.loadEdges(ctx, cid, true)
		if err != nil {
			return err
		}
		for _, e := range refs {
			if e.Target.ID == 0 || e.Edge.Kind == model.EdgeTemporal {
				continue
			}
			// Don't fold low-confidence guesses (e.g. the 0.3 ERB/i18n
			// edges) into the class's callees — that would re-admit exactly
			// what blast and the graph confidence floor filter out.
			if e.Edge.Confidence < extract.ConfidenceUnresolved {
				continue
			}
			if _, skip := exclude[e.Target.ID]; skip {
				continue
			}
			if _, dup := seen[e.Target.ID]; dup {
				continue
			}
			// First member edge to a given target wins; the displayed
			// confidence is first-seen (by edge id), not the max across members.
			seen[e.Target.ID] = struct{}{}
			sc.Outbound = append(sc.Outbound, e)
		}
	}
	return nil
}

// childSymbolIDs returns the ids of symbols whose parent is parentID.
func (a *Adapter) childSymbolIDs(ctx context.Context, parentID int64) ([]int64, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM sense_symbols WHERE parent_id = ?`, parentID)
	if err != nil {
		return nil, fmt.Errorf("sqlite childSymbolIDs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("sqlite childSymbolIDs scan: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
