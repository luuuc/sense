package blast

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

// A walk that stops half way must say so: a short list read as a complete one
// is worse than an error.
func TestWalkThroughInterfacesReportsFailure(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	state := func() *bfsState {
		return &bfsState{visited: map[int64]int{1: 0, 2: 1}, pathConf: map[int64]float64{2: 1}}
	}
	opts := Options{MaxHops: 3}.withDefaults()

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := state().walkThroughInterfaces(cancelled, db, opts, false); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled walk returned %v", err)
	}
	// An empty database has no tables to read.
	if err := state().walkThroughInterfaces(context.Background(), db, opts, false); err == nil {
		t.Error("a failed interface lookup was swallowed")
	}
	if _, err := (&bfsState{overrides: []sqlite.Override{{Method: 2, Parent: 3}}}).dropInheritedCalls(context.Background(), db, nil); err == nil {
		t.Error("a failed lookup of the inherited calls was swallowed")
	}
	// Nothing reached at hop 1 to look up, so the failure is the next hop's.
	next := state()
	next.visited = map[int64]int{1: 0}
	next.frontier = []int64{1}
	if err := next.expandOneHop(context.Background(), db, 1, opts); err == nil {
		t.Error("a failed hop was swallowed")
	}
	last := &bfsState{visited: map[int64]int{2: opts.MaxHops}, pathConf: map[int64]float64{2: 1}}
	if err := last.countBeyond(context.Background(), db, opts); err == nil {
		t.Error("a failed count past the hop limit was swallowed")
	}
}

// The same for each read a walk makes, on a database that answers the others.
func TestWalkReportsEachFailedRead(t *testing.T) {
	db, class, _ := openRetentionFaultDB(t)
	t.Cleanup(disarmBlastFaults)
	ctx, opts := context.Background(), Options{MaxHops: 1}.withDefaults()
	overrides := []sqlite.Override{{Method: class.ID, Parent: class.ID}}
	method := model.Symbol{ID: class.ID, Kind: model.KindMethod}
	const hop, interfaces, inherited, children = "SELECT source_id, target_id, kind", "WITH RECURSIVE above(impl", "WITH pair(method", "parent_id IN"
	seed := func(s model.Symbol) func() error {
		return func() error { _, err := seedFrontier(ctx, db, s, []int64{s.ID}); return err }
	}
	expand := func() error { _, err := expandFrontier(ctx, db, []int64{class.ID}); return err }
	for name, tc := range map[string]struct {
		query string
		rows  blastRowsFaultMode
		read  func() error
	}{
		"children of the subject":   {children, blastRowsNone, seed(class)},
		"interfaces of the subject": {interfaces, blastRowsNone, seed(method)},
		"an interface's row":        {interfaces, blastRowsScan, seed(method)},
		"a caller's row":            {hop, blastRowsScan, expand},
		"the next caller":           {hop, blastRowsNext, expand},
		"inherited calls": {inherited, blastRowsNone, func() error {
			return (&bfsState{overrides: overrides}).expandOneHop(ctx, db, 1, opts)
		}},
		"interfaces during a whole walk": {interfaces, blastRowsNone, func() error {
			return (&bfsState{visited: map[int64]int{class.ID: 0}}).walk(ctx, db, opts)
		}},
		"inherited calls through an interface": {inherited, blastRowsNone, func() error {
			return (&bfsState{overrides: overrides}).walkThroughInterfaces(ctx, db, opts, false)
		}},
		"the callers' symbols": {"FROM sense_symbols", blastRowsNone, func() error {
			_, err := (&bfsState{}).hydrate(ctx, db, class, []int64{class.ID}, nil)
			return err
		}},
	} {
		disarmBlastFaults()
		if err := tc.read(); err != nil {
			t.Fatalf("%s: a healthy read failed: %v", name, err)
		}
		if tc.rows == blastRowsNone {
			armBlastQueryFault(tc.query)
		} else {
			armBlastRowsFault(tc.query, tc.rows)
		}
		if err := tc.read(); err == nil {
			t.Errorf("%s: the failure was swallowed", name)
		}
	}
}

func TestWideInterfaceLookupReportsFailure(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := leaveOutFakes(context.Background(), db, []InterfaceMethod{{Impl: 1, Iface: 2}, {Impl: 1, Iface: 3, Wide: true}}); err == nil {
		t.Error("a failed lookup of the implementations was swallowed")
	}
}
