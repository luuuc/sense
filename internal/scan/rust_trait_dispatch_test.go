package scan_test

import (
	"context"
	"testing"

	"github.com/luuuc/sense/internal/sqlite"
)

// The handler's call lands on the trait method; query-time dispatch reaches
// the impl from there. "Who can write an order?" is then one hop from
// PgOrderRepo::insert to create_order.
func TestRustTraitCallFansOutToImpls(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, axumStateFixture)
	mustScan(t, root)
	db := openSnapshotDB(t, root)

	equiv, err := sqlite.DispatchMethodIDs(context.Background(), db, symbolID(t, root, "PgOrderRepo::insert"))
	if err != nil {
		t.Fatal(err)
	}
	trait := symbolID(t, root, "OrderRepo::insert")
	found := false
	for _, id := range equiv {
		found = found || id == trait
	}
	if !found {
		t.Fatalf("PgOrderRepo::insert dispatches to %v, want OrderRepo::insert (%d)", equiv, trait)
	}
	if n := callerCount(t, root, "OrderRepo::insert"); n != 1 {
		t.Errorf("OrderRepo::insert has %d callers, want create_order", n)
	}
}

// `impl shapes::Draw for Circle` against a trait in an inline module: the
// inherits edge resolves, so Circle::draw is a dispatch target of the trait.
func TestRustInlineModuleTraitImplResolves(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{"src/lib.rs": `mod shapes {
    pub trait Draw {
        fn draw(&self);
    }
}

pub struct Circle;

impl shapes::Draw for Circle {
    fn draw(&self) {}
}

pub fn paint(d: &dyn shapes::Draw) {
    d.draw();
}
`})
	mustScan(t, root)
	db := openSnapshotDB(t, root)
	equiv, err := sqlite.DispatchMethodIDs(context.Background(), db, symbolID(t, root, "shapes::Draw::draw"))
	if err != nil {
		t.Fatal(err)
	}
	if circle := symbolID(t, root, "Circle::draw"); len(equiv) != 1 || equiv[0] != circle {
		t.Errorf("shapes::Draw::draw dispatches to %v, want [Circle::draw %d]", equiv, circle)
	}
	if n := callerCount(t, root, "shapes::Draw::draw"); n != 1 {
		t.Errorf("shapes::Draw::draw has %d callers, want paint", n)
	}
}
