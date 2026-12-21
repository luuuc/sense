package blast_test

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/blast"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/sqlite"
)

// scanTree writes files under a temp root, scans it, and opens the index.
func scanTree(t *testing.T, files map[string]string) (*sql.DB, *sqlite.Adapter) {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		writeFile(t, filepath.Join(root, rel), body)
	}
	ctx := context.Background()
	if _, err := scan.Run(ctx, scan.Options{Root: root, Output: &bytes.Buffer{}, Warnings: io.Discard}); err != nil {
		t.Fatalf("scan.Run: %v", err)
	}
	dbPath := filepath.Join(root, ".sense", "index.db")
	adapter, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, adapter
}

// assertReachesThroughInterface blasts the concrete method and requires the
// caller that reaches it only through its interface/trait method, without
// listing that interface method itself as a dependent.
func assertReachesThroughInterface(t *testing.T, db *sql.DB, a *sqlite.Adapter, impl, iface, caller string) {
	t.Helper()
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, impl)}, blast.Options{})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	callerID, ifaceID := idOf(t, a, caller), idOf(t, a, iface)
	found := false
	ids := make([]int64, 0, len(res.DirectCallers)+len(res.IndirectCallers))
	for _, c := range res.DirectCallers {
		ids = append(ids, c.ID)
	}
	for _, c := range res.IndirectCallers {
		ids = append(ids, c.Symbol.ID)
	}
	for _, id := range ids {
		if id == callerID {
			found = true
		}
		if id == ifaceID {
			t.Errorf("%s listed as a dependent of %s; it is the same method seen through its interface", iface, impl)
		}
	}
	if !found {
		t.Errorf("blast on %s misses %s, which calls it through %s: direct %+v", impl, caller, iface, res.DirectCallers)
	}
}

// Changing an impl method changes what every caller of its trait method runs:
// `app.orders.insert(&req)` through `Arc<dyn OrderRepo>` runs
// PgOrderRepo::insert. Blast on the impl must say so instead of reporting
// nothing affected.
func TestBlastOnRustImplReachesTraitCallers(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"Cargo.toml":      "[package]\nname = \"orders\"\n",
		"src/main.rs":     "mod app;\nmod handlers;\nmod repo;\n",
		"src/app.rs":      "use std::sync::Arc;\nuse crate::repo::OrderRepo;\n\npub struct AppState {\n    pub orders: Arc<dyn OrderRepo>,\n}\n",
		"src/repo.rs":     "pub trait OrderRepo {\n    fn insert(&self);\n}\n\npub struct PgOrderRepo;\n\nimpl OrderRepo for PgOrderRepo {\n    fn insert(&self) {}\n}\n",
		"src/handlers.rs": "use crate::app::AppState;\n\npub fn create_order(app: &AppState) {\n    app.orders.insert();\n}\n",
	})
	assertReachesThroughInterface(t, db, a, "PgOrderRepo::insert", "OrderRepo::insert", "create_order")
}

// The same seam in Go: CreateOrder holds an OrderRepo and calls Insert; the
// *PgOrderRepo method is what runs.
func TestBlastOnGoMethodReachesInterfaceCallers(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"go.mod": "module example.com/shop\n\ngo 1.22\n",
		"repo/repo.go": `package repo

type OrderRepo interface {
	Insert()
}

type PgOrderRepo struct{}

func (p *PgOrderRepo) Insert() {}

func CreateOrder(r OrderRepo) {
	r.Insert()
}

type MemRepo struct{}

func (m *MemRepo) Insert() {}

func SeedMemory(m *MemRepo) {
	m.Insert()
}
`,
	})
	assertReachesThroughInterface(t, db, a, "repo.PgOrderRepo.Insert", "repo.OrderRepo.Insert", "repo.CreateOrder")

	// A sibling implementation's own callers run MemRepo.Insert, never
	// PgOrderRepo.Insert: only the interface's callers are shared.
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "repo.PgOrderRepo.Insert")}, blast.Options{})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	seedMem := idOf(t, a, "repo.SeedMemory")
	mem, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "repo.MemRepo.Insert")}, blast.Options{})
	if err != nil || !hasCaller(mem.DirectCallers, seedMem) {
		t.Fatalf("fixture: repo.SeedMemory must call repo.MemRepo.Insert, got %+v (%v)", mem.DirectCallers, err)
	}
	if hasCaller(res.DirectCallers, seedMem) {
		t.Errorf("repo.SeedMemory calls MemRepo.Insert directly; it is not affected by PgOrderRepo.Insert")
	}
}

func hasCaller(callers []model.Symbol, id int64) bool {
	for _, c := range callers {
		if c.ID == id {
			return true
		}
	}
	return false
}

// A test double satisfies the interface too, but production never runs it:
// changing a fake in a _test.go file affects no caller of the interface.
func TestBlastOnTestFakeSkipsInterfaceCallers(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"go.mod": "module example.com/shop\n\ngo 1.22\n",
		"repo/repo.go": `package repo

type OrderRepo interface {
	Insert()
}

func CreateOrder(r OrderRepo) {
	r.Insert()
}
`,
		"repo/repo_test.go": `package repo

type fakeRepo struct{}

func (f *fakeRepo) Insert() {}
`,
	})
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "repo.fakeRepo.Insert")}, blast.Options{})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if hasCaller(res.DirectCallers, idOf(t, a, "repo.CreateOrder")) {
		t.Errorf("blast on a test fake lists repo.CreateOrder, a production caller of the interface it satisfies")
	}
}

// The Spring seam in Kotlin: OrderService holds a PaymentGateway, imported
// from another package, and StripeGateway is the bean that implements it.
// A Kotlin interface shares class_declaration with a class in its grammar;
// indexed as a class it never dispatched, and blast on the bean found nothing.
func TestBlastOnKotlinBeanReachesInterfaceCallers(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"src/main/kotlin/shop/pay/PaymentGateway.kt": "package shop.pay\n\ninterface PaymentGateway {\n    fun charge(amount: Int)\n}\n",
		"src/main/kotlin/shop/pay/StripeGateway.kt":  "package shop.pay\n\n@Component\nclass StripeGateway : PaymentGateway {\n    override fun charge(amount: Int) {\n        println(amount)\n    }\n}\n",
		"src/main/kotlin/shop/orders/OrderService.kt": `package shop.orders

import shop.pay.PaymentGateway

@Service
class OrderService(private val payments: PaymentGateway) {
    fun place() {
        payments.charge(1)
    }
}
`,
	})
	assertReachesThroughInterface(t, db, a, "shop.pay.StripeGateway.charge", "shop.pay.PaymentGateway.charge", "shop.orders.OrderService.place")
}
