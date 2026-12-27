package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/blast"
	"github.com/luuuc/sense/internal/mcpio"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

const (
	// DispatchInferredConfidence is what a certain call to one method is worth
	// as a call to another that it may run.
	DispatchInferredConfidence = 0.8
	// maxDispatchInferred caps the callers shown; the response counts the rest.
	maxDispatchInferred = 50
)

// dispatchCallers collects the callers of the methods that may run a subject.
type dispatchCallers struct {
	shown map[string]struct{} // direct callers and the refs so far, by name
	weak  map[string]struct{} // callers below the floor
	refs  []mcpio.DispatchInferredRef
}

// resolveDispatchCallers returns the callers that reach a method under another
// name: that of the interface it implements, of an implementation of it, or of
// the parent-class method it overrides. Direct callers say nothing about these,
// so they are looked up however many of those there are. Each keeps its own
// confidence. The floor applies to the callers of a parent class only: many of
// those are guessed from the name alone. The response counts the callers below
// it or past the cap, so that it does not call itself complete.
func (h *handlers) resolveDispatchCallers(ctx context.Context, root *model.SymbolContext, resp *mcpio.GraphResponse, minConfidence float64, lookup mcpio.FileLookup) []mcpio.DispatchInferredRef {
	if root.Symbol.Kind != model.KindMethod {
		return nil
	}
	found := dispatchCallers{shown: map[string]struct{}{}, weak: map[string]struct{}{}}
	for _, c := range resp.Edges.CalledBy {
		found.shown[c.Symbol] = struct{}{}
	}
	// A failed lookup leaves the rest of the answer standing.
	methods, _ := sqlite.DispatchMethodIDs(ctx, h.db, root.Symbol.ID)
	parents, _ := sqlite.OverriddenMethodIDs(ctx, h.db, root.Symbol.ID)
	above := slices.Concat(methods, parents)
	inherited, _ := h.inheritedCalls(ctx, root.Symbol.ID, above)
	for _, id := range above {
		floor := 0.0
		if slices.Contains(parents, id) {
			floor = minConfidence
		}
		if method, err := h.adapter.ReadSymbol(ctx, id); err == nil {
			found.add(method, inherited, floor, lookup)
		}
	}
	for caller := range found.shown {
		delete(found.weak, caller)
	}

	slices.SortStableFunc(found.refs, byWorth)
	cut := max(0, len(found.refs)-maxDispatchInferred)
	mcpio.LeaveOut(resp, len(found.weak), cut)
	return found.refs[:len(found.refs)-cut]
}

// surer returns the ids of the callers that are more than a guess.
func surer(callers []mcpio.DispatchInferredRef) []int64 {
	var ids []int64
	for _, c := range callers {
		if c.Confidence >= mcpio.GraphConfidenceFloor {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

// callersThrough finds, for the later steps of a graph, the callers that reach
// a method through its interface or parent class. wide collects the interface
// methods it stopped at because their callers do not tell which method runs.
type callersThrough struct {
	h    *handlers
	wide []string
}

func (t *callersThrough) find(ctx context.Context, reached []int64) ([]model.EdgeRef, error) {
	pairs, err := blast.InterfaceMethods(ctx, t.h.db, reached)
	if err != nil {
		return nil, err
	}
	var overrides []sqlite.Override
	for _, p := range pairs {
		overrides = append(overrides, sqlite.Override{Method: p.Impl, Parent: p.Iface})
	}
	inherited, err := sqlite.InheritedCalls(ctx, t.h.db, overrides)
	if err != nil {
		return nil, err
	}
	var refs []model.EdgeRef
	done := map[int64]struct{}{}
	for _, p := range pairs {
		if _, seen := done[p.Iface]; seen {
			continue
		}
		done[p.Iface] = struct{}{}
		method, err := t.h.adapter.ReadSymbol(ctx, p.Iface)
		if err != nil {
			return nil, err
		}
		if p.Wide {
			t.wide = append(t.wide, qualifiedOrNameRef(method.Symbol))
			continue
		}
		refs = append(refs, certainCalls(method, inherited)...)
	}
	return refs, nil
}

// certainCalls returns the calls to method, except the inherited and the
// guessed ones, each worth what it is as a call to a method that may run.
func certainCalls(method *model.SymbolContext, inherited map[sqlite.InheritedCall]struct{}) []model.EdgeRef {
	var refs []model.EdgeRef
	for _, e := range method.Inbound {
		_, drop := inherited[sqlite.InheritedCall{Caller: e.Target.ID, Parent: method.Symbol.ID}]
		e.Edge.Confidence *= DispatchInferredConfidence
		if drop || e.Edge.Kind != model.EdgeCalls || e.Edge.Confidence < mcpio.GraphConfidenceFloor {
			continue
		}
		refs = append(refs, e)
	}
	return refs
}

// stoppedAt says which interface methods the walk did not go through.
func stoppedAt(wide []string) string {
	return fmt.Sprintf("Later steps stop at %s: many types implement it and much code calls it, so a caller does not tell which one runs. Ask sense_graph for it to see them.", strings.Join(wide[:min(len(wide), 3)], ", "))
}

// cutNote keeps what the verdict said when the answer was also cut.
func cutNote(resp *mcpio.GraphResponse) string {
	if resp.Completeness.Verdict == "complete" {
		return ""
	}
	return " " + resp.Completeness.Advice
}

// inheritedCalls returns the calls to the methods above one that never run it.
func (h *handlers) inheritedCalls(ctx context.Context, methodID int64, above []int64) (map[sqlite.InheritedCall]struct{}, error) {
	overrides := make([]sqlite.Override, len(above))
	for i, id := range above {
		overrides[i] = sqlite.Override{Method: methodID, Parent: id}
	}
	return sqlite.InheritedCalls(ctx, h.db, overrides)
}

// add takes in the callers of method, except the inherited calls, those below
// the floor, and those already shown.
func (d *dispatchCallers) add(method *model.SymbolContext, inherited map[sqlite.InheritedCall]struct{}, floor float64, lookup mcpio.FileLookup) {
	via := qualifiedOrNameRef(method.Symbol)
	for _, e := range method.Inbound {
		if _, drop := inherited[sqlite.InheritedCall{Caller: e.Target.ID, Parent: method.Symbol.ID}]; drop || e.Edge.Kind != model.EdgeCalls || e.Target.ID == 0 {
			continue
		}
		caller := qualifiedOrNameRef(e.Target)
		if _, dup := d.shown[caller]; dup {
			continue
		}
		if e.Edge.Confidence < floor {
			d.weak[caller] = struct{}{}
			continue
		}
		d.shown[caller] = struct{}{}
		d.refs = append(d.refs, dispatchRef(e, caller, via, lookup))
	}
}

// byWorth puts production callers before tests, then the surer ones first: the
// last are the first to be cut.
func byWorth(a, b mcpio.DispatchInferredRef) int {
	return cmp.Or(mcpio.TestRank(a.File)-mcpio.TestRank(b.File), cmp.Compare(b.Confidence, a.Confidence))
}

func dispatchRef(e model.EdgeRef, caller, via string, lookup mcpio.FileLookup) mcpio.DispatchInferredRef {
	var file *string
	if path, ok := lookup(e.Target.FileID); ok {
		file = &path
	}
	return mcpio.DispatchInferredRef{
		ID:         e.Target.ID,
		Symbol:     caller,
		File:       file,
		LineStart:  e.Target.LineStart,
		LineEnd:    e.Target.LineEnd,
		Ref:        mcpio.FormatRefPtr(file, e.Target.LineStart),
		Via:        via,
		Confidence: mcpio.Confidence(DispatchInferredConfidence * e.Edge.Confidence),
	}
}
