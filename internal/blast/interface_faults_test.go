package blast

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	_ "modernc.org/sqlite"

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
}
