package sqlite_test

import (
	"context"
	"errors"
	"testing"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

// cancelledAfter is a context that is cancelled once Err was asked n times.
type cancelledAfter struct {
	context.Context
	n int
}

func (c *cancelledAfter) Err() error {
	if c.n--; c.n < 0 {
		return context.Canceled
	}
	return nil
}

// calledBy is a graph whose root, symbol 1, has symbol 2 on the given side.
func calledBy(direction model.Direction) *model.GraphResult {
	edges := []model.EdgeRef{{Edge: model.Edge{Kind: model.EdgeCalls, Confidence: 1}, Target: model.Symbol{ID: 2}}}
	r := &model.GraphResult{Root: model.SymbolContext{Symbol: model.Symbol{ID: 1}}}
	if direction == model.DirectionCallees {
		r.Root.Outbound = edges
	} else {
		r.Root.Inbound = edges
	}
	return r
}

// A walk that stops half way says so: its callers would be read as all of them.
func TestWalkGraphReportsFailure(t *testing.T) {
	open, closed := openOverrides(t), openOverrides(t)
	_ = closed.Close()
	for _, direction := range []model.Direction{model.DirectionCallers, model.DirectionCallees} {
		if err := closed.WalkGraph(context.Background(), calledBy(direction), sqlite.GraphWalk{Depth: 2, Direction: direction}); err == nil {
			t.Errorf("%v: a failed read was swallowed", direction)
		}
	}
	for n := range 2 {
		ctx := &cancelledAfter{context.Background(), n}
		if err := open.WalkGraph(ctx, calledBy(model.DirectionCallers), sqlite.GraphWalk{Depth: 2, Direction: model.DirectionCallers}); !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled after %d checks: err = %v", n, err)
		}
	}
	lost := errors.New("lost")
	through := func(context.Context, []int64) ([]model.EdgeRef, error) { return nil, lost }
	if err := open.WalkGraph(context.Background(), calledBy(model.DirectionCallers), sqlite.GraphWalk{Depth: 2, Direction: model.DirectionCallers, Through: through}); !errors.Is(err, lost) {
		t.Errorf("err = %v, want that of the lookup through other names", err)
	}
}

// Middle.flush (22) calls Base.save (11), a member of Base (10). A damaged edge
// into either must not leave an answer that looks whole.
func TestReadSymbolGraphReportsADamagedEdge(t *testing.T) {
	for name, tc := range map[string]struct {
		damaged string
		root    int64
	}{
		"to a member of the root": {`UPDATE sense_edges SET line = 'x' WHERE target_id = 11`, 10},
		"at the second step":      {`INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence, line) VALUES (32, 22, 'calls', 1, 1.0, 'x')`, 11},
	} {
		a := openOverrides(t, overrideTree, overrideEdges, tc.damaged)
		if _, err := a.ReadSymbolGraph(context.Background(), tc.root, 2, model.DirectionCallers, 0); err == nil {
			t.Errorf("%s: the failure was swallowed", name)
		}
	}
}

// A step cut short by the cap says so, in either direction.
func TestWalkGraphSaysWhenAStepIsCut(t *testing.T) {
	a := openOverrides(t, overrideTree, `INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence) VALUES
		(31, 22, 'calls', 1, 1.0), (22, 11, 'calls', 1, 1.0), (22, 41, 'calls', 1, 1.0), (32, 22, 'calls', 1, 1.0), (22, 21, 'calls', 1, 1.0)`)
	for root, direction := range map[int64]model.Direction{31: model.DirectionCallees, 11: model.DirectionCallers} {
		got, err := a.ReadSymbolGraph(context.Background(), root, 2, direction, 1)
		if err != nil || !got.Truncated {
			t.Errorf("from %d: err %v, truncated %v", root, err, got != nil && got.Truncated)
		}
	}
}
