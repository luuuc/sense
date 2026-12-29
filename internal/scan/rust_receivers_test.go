package scan_test

import (
	"path/filepath"
	"testing"
)

// The pitch's Axum shape across files: AppState (and the trait object it
// holds) in one file, the handler reaching it through a State extractor and a
// field in another. The call must bind the trait method, so query-time
// dispatch can fan it out to PgOrderRepo.
var axumStateFixture = map[string]string{
	"src/state.rs": `pub mod app {
    pub struct AppState {
        pub orders: Arc<dyn OrderRepo>,
        pub runtime: Runtime,
    }
}

pub struct Runtime {
    pub mailer: Mailer,
}
`,
	"src/repo.rs": `pub trait OrderRepo {
    fn insert(&self, order: &NewOrder);
}

pub struct PgOrderRepo;

impl OrderRepo for PgOrderRepo {
    fn insert(&self, order: &NewOrder) {}
}

pub struct Mailer;

impl Mailer {
    pub fn send(&self) {}
}

pub struct Cache;

impl Cache {
    pub fn insert(&self) {}
}
`,
	"src/handlers.rs": `pub async fn create_order(State(app): State<AppState>, Json(req): Json<NewOrder>) {
    app.orders.insert(&req).await;
    app.runtime.mailer.send();
}
`,
}

func TestRustFieldChainBindsAcrossFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, axumStateFixture)
	mustScan(t, root)

	db := openSnapshotDB(t, root)
	for _, target := range []string{"OrderRepo::insert", "Mailer::send"} {
		var conf float64
		err := db.QueryRow(`
			SELECT e.confidence FROM sense_edges e
			JOIN sense_symbols s ON s.id = e.source_id
			JOIN sense_symbols d ON d.id = e.target_id
			WHERE s.qualified = 'create_order' AND d.qualified = ? AND e.kind = 'calls'`,
			target).Scan(&conf)
		if err != nil {
			t.Errorf("create_order -> %s: %v", target, err)
			continue
		}
		if conf < 0.9 {
			t.Errorf("create_order -> %s confidence %v, want >= 0.9", target, conf)
		}
	}
	if n := callerCount(t, root, "Cache::insert"); n != 0 {
		t.Errorf("Cache::insert has %d callers; the chain must not fall back to a same-named method", n)
	}
}

// Two crates each declare an AppState whose `orders` field holds a different
// type. The walk cannot tell which struct a handler is on, so it declines and
// neither repo's insert gains a typed caller.
func TestRustFieldChainDeclinesConflictingStructs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"a/state.rs": "pub struct AppState {\n    pub orders: PgRepo,\n}\n",
		"b/state.rs": "pub struct AppState {\n    pub orders: MemRepo,\n}\n",
		"a/repo.rs":  "pub struct PgRepo;\nimpl PgRepo {\n    pub fn insert(&self) {}\n}\n",
		"b/repo.rs":  "pub struct MemRepo;\nimpl MemRepo {\n    pub fn insert(&self) {}\n}\n",
		"a/handlers.rs": "pub async fn create(State(app): State<AppState>) {\n" +
			"    app.orders.insert();\n}\n",
	})
	mustScan(t, root)
	db := openSnapshotDB(t, root)
	for _, target := range []string{"PgRepo::insert", "MemRepo::insert"} {
		var n int
		if err := db.QueryRow(`
			SELECT count(*) FROM sense_edges e
			JOIN sense_symbols d ON d.id = e.target_id
			WHERE d.qualified = ? AND e.kind = 'calls' AND e.confidence >= 0.9`,
			target).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s gained %d typed caller(s) through a conflicting field", target, n)
		}
	}
}

// Editing only the handler file must leave the chain bound: a rescan has to
// match a fresh scan even though AppState's file was not re-extracted.
func TestRustFieldChainSurvivesHandlerOnlyRescan(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, axumStateFixture)
	// A non-Rust struct holding a field: its persisted composes edge is skipped.
	writeFile(t, filepath.Join(root, "pkg/other.go"), "package pkg\n\ntype Holder struct {\n\torders Repo\n}\n\ntype Repo struct{}\n")
	mustScan(t, root)
	writeFile(t, filepath.Join(root, "src/handlers.rs"), axumStateFixture["src/handlers.rs"]+"// edited\n")
	mustScan(t, root)
	if n := callerCount(t, root, "OrderRepo::insert"); n != 1 {
		t.Errorf("OrderRepo::insert has %d callers after a handler-only rescan, want 1", n)
	}
}
