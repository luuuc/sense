package dead_test

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/dead"
	"github.com/luuuc/sense/internal/scan"
)

// An Axum handler is named only in the route table. The route edge keeps it
// out of the dead-code list; a handler no route names stays in it.
func TestAxumRoutedHandlersAreNotDead(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "Cargo.toml"), "[package]\nname = \"svc\"\n\n[dependencies]\naxum = \"0.8\"\n")
	writeFile(t, filepath.Join(root, "src/main.rs"), "mod handlers;\nmod routes;\n\nfn main() {\n    routes::app();\n}\n")
	writeFile(t, filepath.Join(root, "src/routes.rs"), `use axum::{Router, routing::get};
use crate::handlers::binds;

pub fn app() -> Router {
    Router::new()
        .route("/binds", get(binds))
        .route("/unbind", get(crate::handlers::unbind).post(crate::handlers::rebind))
}
`)
	writeFile(t, filepath.Join(root, "src/handlers.rs"), `pub(crate) async fn binds() {}

pub(crate) async fn unbind() {}

pub(crate) async fn rebind() {}

pub(crate) async fn orphan() {}
`)
	ctx := context.Background()
	if _, err := scan.Run(ctx, scan.Options{Root: root, Output: &bytes.Buffer{}, Warnings: io.Discard}); err != nil {
		t.Fatalf("scan.Run: %v", err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	result, err := dead.FindDead(ctx, db, dead.Options{})
	if err != nil {
		t.Fatalf("FindDead: %v", err)
	}
	found := verdictByQualified(result)
	for _, routed := range []string{"binds", "unbind", "rebind"} {
		if v, ok := found[routed]; ok {
			t.Errorf("routed handler %s reported %s", routed, v)
		}
	}
	if _, ok := found["orphan"]; !ok {
		t.Errorf("orphan has no route and no caller; findings %v", found)
	}
}
