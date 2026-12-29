package scan_test

import "testing"

// A two-crate workspace where two functions share a name. The handler's `use`
// says which one it calls; an external crate's `spawn` must not land on the
// repo's own spawn.
var cargoWorkspace = map[string]string{
	"Cargo.toml": "[workspace]\nmembers = [\"app\", \"core-lib\"]\n",
	"app/Cargo.toml": "[package]\nname = \"app\"\nversion = \"0.1.0\"\n\n[dependencies]\n" +
		"tokio = { version = \"1\", features = [\"rt\"] }\n" +
		"engine = { package = \"engine-impl\", path = \"../engine\" }\n",
	"engine/Cargo.toml":   "[package]\nname = \"engine-impl\"\n\n[lib]\nname = \"motor\"\n",
	"engine/src/lib.rs":   "pub fn ignite() {}\n\npub fn turn() {}\n",
	"core-lib/Cargo.toml": "[package]\nname = \"core-lib\"\nversion = \"0.1.0\"\n\n[dependencies]\nname = \"not-a-package-name\"\n",
	"app/src/lib.rs":      "pub mod fixtures;\npub mod handlers;\npub mod runtime;\n",
	"app/src/fixtures.rs": "pub fn make_user() {}\n",
	"app/src/runtime.rs":  "pub fn spawn() {}\n",
	"core-lib/src/lib.rs": "pub mod room;\n",
	"core-lib/src/room.rs": "pub fn make_user() {}\n\npub struct RoomService;\n\n" +
		"impl RoomService {\n    pub fn create() {}\n}\n",
	"app/src/handlers.rs": `use crate::fixtures::make_user;
use core_lib::room::RoomService;
use tokio::spawn;

pub fn handle() {
    make_user();
    RoomService::create();
    spawn();
    engine::ignite();
    motor::turn();
}
`,
}

func TestRustUsePathsBindAcrossTheWorkspace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, cargoWorkspace)
	mustScan(t, root)
	db := openSnapshotDB(t, root)

	rows, err := db.Query(`
		SELECT d.qualified, f.path, e.confidence FROM sense_edges e
		JOIN sense_symbols s ON s.id = e.source_id
		JOIN sense_symbols d ON d.id = e.target_id
		JOIN sense_files f ON f.id = d.file_id
		WHERE s.qualified = 'handle' AND e.kind = 'calls'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	got := map[string]string{}
	for rows.Next() {
		var q, p string
		var c float64
		if err := rows.Scan(&q, &p, &c); err != nil {
			t.Fatal(err)
		}
		got[q+" @ "+p] = "ok"
		if c < 1.0 {
			t.Errorf("%s @ %s bound at %v, want 1.0 (the use path witnesses it)", q, p, c)
		}
	}
	for _, want := range []string{
		"make_user @ app/src/fixtures.rs",
		"RoomService::create @ core-lib/src/room.rs",
		"ignite @ engine/src/lib.rs", // renamed path dependency: not external
		"turn @ engine/src/lib.rs",   // [lib] name is the crate's name in code
	} {
		if got[want] == "" {
			t.Errorf("missing %s; got %v", want, got)
		}
	}
	if len(got) != 4 {
		t.Errorf("handle calls %v; tokio's spawn must not bind the repo's spawn", got)
	}
}
