package blast_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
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

// Angular injects the abstract class and runs the class provided for it.
func TestBlastOnAngularServiceReachesCallersOfItsAbstractClass(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"libs/pay.ts":      "export abstract class PayService {\n  abstract charge(): void;\n}\n",
		"libs/real-pay.ts": "import { PayService } from './pay';\nexport class RealPayService extends PayService {\n  charge() {}\n}\n",
		"app/cart.component.ts": `import { Component, inject } from '@angular/core';
import { PayService } from '../libs/pay';
@Component({ selector: 'app-cart', templateUrl: './cart.component.html' })
export class CartComponent {
  private pay = inject(PayService);
  submit() { this.pay.charge(); }
}
`,
		"app/cart.component.html": `<button (click)="submit()"></button>`,
		"app/shop.component.ts":   "import { Component } from '@angular/core';\n@Component({ template: '<app-cart/>' })\nexport class ShopComponent {}\n",
	})
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "RealPayService.charge")}, blast.Options{MaxHops: 4})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if !hasCaller(res.DirectCallers, idOf(t, a, "CartComponent.submit")) {
		t.Errorf("direct callers = %+v, want CartComponent.submit", res.DirectCallers)
	}
	for _, name := range []string{"CartComponent", "ShopComponent"} {
		if !slices.ContainsFunc(res.IndirectCallers, func(h blast.CallerHop) bool { return h.Symbol.Qualified == name }) {
			t.Errorf("%s is not reached: %+v", name, res.IndirectCallers)
		}
	}
}

// A layered application calls every service through its interface, so the walk
// must cross one at each step, not only at the method it starts from.
var javaLayers = map[string]string{
	"src/main/java/shop/AssetDao.java":       "package shop;\npublic class AssetDao { public void write() { } }\n",
	"src/main/java/shop/AssetService.java":   "package shop;\npublic interface AssetService { void save(); }\n",
	"src/main/java/shop/BaseAssets.java":     "package shop;\npublic class BaseAssets implements AssetService {\n  private AssetDao dao;\n  public void save() { dao.write(); }\n}\n",
	"src/main/java/shop/ImportService.java":  "package shop;\npublic interface ImportService { void load(); }\n",
	"src/main/java/shop/CsvImport.java":      "package shop;\npublic class CsvImport implements ImportService {\n  private AssetService assets;\n  public void load() { assets.save(); }\n}\n",
	"src/main/java/shop/ImportEndpoint.java": "package shop;\npublic class ImportEndpoint {\n  private ImportService imports;\n  public void post() { imports.load(); }\n}\n",
}

// The hop limit can stop the walk after it crossed an interface: the callers one
// hop further are counted there too.
func TestBlastCountsCallersPastTheHopLimitBehindAnInterface(t *testing.T) {
	tree := maps.Clone(javaLayers)
	tree["src/main/java/shop/Nightly.java"] = "package shop;\npublic class Nightly {\n  private CsvImport csv;\n  public void run() { csv.load(); }\n}\n"
	db, a := scanTree(t, tree)
	for hops, want := range map[int]int{2: 1, 5: 0} {
		res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "AssetDao.write")}, blast.Options{MaxHops: hops})
		if err != nil {
			t.Fatalf("Compute: %v", err)
		}
		if res.BeyondMaxHops != want {
			t.Errorf("MaxHops %d: BeyondMaxHops = %d, want %d (Nightly.run calls CsvImport.load, reached at hop 2)", hops, res.BeyondMaxHops, want)
		}
	}
}

func TestBlastCrossesAnInterfaceAtEveryStep(t *testing.T) {
	db, a := scanTree(t, javaLayers)
	assertReachesThroughInterface(t, db, a, "AssetDao.write", "AssetService.save", "CsvImport.load")
	assertReachesThroughInterface(t, db, a, "AssetDao.write", "ImportService.load", "ImportEndpoint.post")

	// Each crossing costs confidence, and the row says which interface led there.
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "AssetDao.write")}, blast.Options{})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	for _, c := range res.IndirectCallers {
		if c.Symbol.Qualified == "ImportEndpoint.post" && c.Via.Qualified != "ImportService.load" {
			t.Errorf("ImportEndpoint.post reached via %s, want ImportService.load", c.Via.Qualified)
		}
	}
	strict, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "AssetDao.write")}, blast.Options{MinConfidence: 0.7})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if strict.TotalAffected != 2 {
		t.Errorf("at 0.7 one interface may be crossed, not two: total %d, want 2 (BaseAssets.save, CsvImport.load)", strict.TotalAffected)
	}
}

// Production never runs a fake, so one in the middle of a chain leads nowhere.
func TestBlastDoesNotCrossAnInterfaceThroughAFake(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"src/main/java/shop/AssetDao.java":     "package shop;\npublic class AssetDao { public void write() { } }\n",
		"src/main/java/shop/AssetService.java": "package shop;\npublic interface AssetService { void save(); }\n",
		"src/main/java/shop/CsvImport.java":    "package shop;\npublic class CsvImport {\n  private AssetService assets;\n  public void load() { assets.save(); }\n}\n",
		"src/test/java/shop/FakeAssets.java":   "package shop;\npublic class FakeAssets implements AssetService {\n  private AssetDao dao;\n  public void save() { dao.write(); }\n}\n",
	})
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "AssetDao.write")}, blast.Options{IncludeTests: true})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if !hasCaller(res.DirectCallers, idOf(t, a, "FakeAssets.save")) || res.TotalAffected != 1 {
		t.Errorf("total %d, direct %+v; want FakeAssets.save alone", res.TotalAffected, res.DirectCallers)
	}
}

// An interface method with a body of its own can also depend on the subject:
// the interface FastSaver.save implements is listed for its own call.
func TestBlastListsACrossedDefaultMethodThatCallsTheSubject(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"src/main/java/shop/AssetDao.java":  "package shop;\npublic class AssetDao { public void write() { } }\n",
		"src/main/java/shop/Batch.java":     "package shop;\npublic class Batch {\n  private AssetDao dao;\n  public void flush() { dao.write(); }\n}\n",
		"src/main/java/shop/Saver.java":     "package shop;\npublic interface Saver { default void save(Batch batch) { batch.flush(); } }\n",
		"src/main/java/shop/FastSaver.java": "package shop;\npublic class FastSaver implements Saver {\n  private AssetDao dao;\n  public void save(Batch batch) { dao.write(); }\n}\n",
	})
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "AssetDao.write")}, blast.Options{})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	for _, c := range res.IndirectCallers {
		if c.Symbol.Qualified == "Saver.save" && c.Via.Qualified == "Batch.flush" {
			return
		}
	}
	t.Errorf("Saver.save calls Batch.flush and is missing: indirect %+v", res.IndirectCallers)
}

// Nightly.run reaches the subject in two steps through an interface and in
// three without one. The plain route is certain, so it is the one reported:
// taking the shorter would also lower the confidence of all that lies behind.
func TestBlastKeepsThePlainRouteOverAShorterInterfaceOne(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"src/main/java/shop/AssetDao.java":     "package shop;\npublic class AssetDao { public void write() { } }\n",
		"src/main/java/shop/AssetService.java": "package shop;\npublic interface AssetService { void save(); }\n",
		"src/main/java/shop/BaseAssets.java":   "package shop;\npublic class BaseAssets implements AssetService {\n  private AssetDao dao;\n  public void save() { dao.write(); }\n}\n",
		"src/main/java/shop/Repair.java":       "package shop;\npublic class Repair {\n  private AssetDao dao;\n  public void fix() { dao.write(); }\n}\n",
		"src/main/java/shop/Cleanup.java":      "package shop;\npublic class Cleanup {\n  private Repair repair;\n  public void sweep() { repair.fix(); }\n}\n",
		"src/main/java/shop/Nightly.java":      "package shop;\npublic class Nightly {\n  private AssetService assets;\n  private Cleanup cleanup;\n  public void run() { assets.save(); cleanup.sweep(); }\n}\n",
	})
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "AssetDao.write")}, blast.Options{})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	for _, c := range res.IndirectCallers {
		if c.Symbol.Qualified == "Nightly.run" {
			if c.Via.Qualified != "Cleanup.sweep" || c.Hops != 3 {
				t.Errorf("Nightly.run at hop %d via %s, want hop 3 via Cleanup.sweep", c.Hops, c.Via.Qualified)
			}
			return
		}
	}
	t.Errorf("Nightly.run is missing: %+v", res.IndirectCallers)
}

// A service with one implementation, called from many places, has a fake in the
// tests of each. It is not an interface that everything implements.
func TestBlastCrossesAnInterfaceThatOnlyTestsImplementWidely(t *testing.T) {
	for _, dir := range []string{"src/test/java/shop/", "src/main/java/shop/"} {
		files := maps.Clone(javaLayers)
		for i := range 12 {
			files[fmt.Sprintf("%sOther%d.java", dir, i)] = fmt.Sprintf("package shop;\npublic class Other%d implements AssetService {\n  public void save() { }\n}\n", i)
			files[fmt.Sprintf("src/main/java/shop/User%d.java", i)] = fmt.Sprintf("package shop;\npublic class User%d {\n  private AssetService assets;\n  public void run() { assets.save(); }\n}\n", i)
		}
		db, a := scanTree(t, files)
		pairs, err := blast.InterfaceMethods(context.Background(), db, []int64{idOf(t, a, "BaseAssets.save")})
		if err != nil || len(pairs) == 0 {
			t.Fatalf("%s: %v %v", dir, pairs, err)
		}
		for _, p := range pairs {
			if want := dir == "src/main/java/shop/"; p.Wide != want {
				t.Errorf("implementations in %s: wide %v, want %v", dir, p.Wide, want)
			}
		}
	}
}
