package scan_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/ignore"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/sqlite"
)

// A TS library reached through barrels, end to end: an alias to a star-only
// index.ts (no symbols of its own), which star-exports a named barrel, which
// forwards to the defining file; plus a same-named class elsewhere for the old
// name lane to pick. The binding must hold on a fresh scan, on a plain rescan
// after an edit to the caller only, and on an incremental rescan of the
// caller alone: the barrel table has to come from persisted state, because
// unchanged barrels are not re-extracted.

const tsCaller = `import { Helper } from '@app/util';

export function run() {
  return new Helper();
}
`

func writeBarrelRepo(t *testing.T, root string) {
	t.Helper()
	files := map[string]string{
		"tsconfig.json":               `{"compilerOptions": {"paths": {"@app/util": ["libs/util/src/index.ts"]}}}`,
		"libs/util/src/index.ts":      "export * from './lib';\n",
		"libs/util/src/lib/index.ts":  "export { Helper } from './helper';\n",
		"libs/util/src/lib/helper.ts": "export class Helper {}\n",
		"apps/other/helper.ts":        "export class Helper {}\n",
		"apps/api/run.ts":             tsCaller,
	}
	for rel, content := range files {
		writeFile(t, filepath.Join(root, rel), content)
	}
}

// helperTarget returns the file holding the Helper that run() instantiates.
func helperTarget(t *testing.T, db *sql.DB) string {
	t.Helper()
	var path string
	err := db.QueryRow(`
		SELECT f.path FROM sense_edges e
		JOIN sense_symbols s ON e.source_id = s.id
		JOIN sense_symbols tg ON e.target_id = tg.id
		JOIN sense_files f ON tg.file_id = f.id
		WHERE s.qualified = 'run' AND tg.qualified = 'Helper' AND e.kind = 'calls'`).Scan(&path)
	if err != nil {
		t.Fatalf("edge query: %v", err)
	}
	return path
}

const helperFile = "libs/util/src/lib/helper.ts"

func TestTSBarrelsResolveOnEveryKindOfScan(t *testing.T) {
	root := t.TempDir()
	writeBarrelRepo(t, root)
	ctx := context.Background()
	if _, err := scan.Run(ctx, quietOpts(root)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := helperTarget(t, openIndex(t, root)); got != helperFile {
		t.Fatalf("fresh scan bound Helper in %s, want %s", got, helperFile)
	}

	// Plain rescan: only the caller changed, so the barrels are skipped.
	writeFile(t, filepath.Join(root, "apps/api/run.ts"), tsCaller+"// edited\n")
	if _, err := scan.Run(ctx, quietOpts(root)); err != nil {
		t.Fatalf("rescan: %v", err)
	}
	if got := helperTarget(t, openIndex(t, root)); got != helperFile {
		t.Errorf("plain rescan bound Helper in %s, want %s", got, helperFile)
	}

	// Incremental rescan of the caller alone.
	writeFile(t, filepath.Join(root, "apps/api/run.ts"), tsCaller+"// edited again\n")
	idx, err := sqlite.Open(ctx, filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatalf("open adapter: %v", err)
	}
	defer func() { _ = idx.Close() }()
	matcher, err := ignore.Build(root, nil)
	if err != nil {
		t.Fatalf("build matcher: %v", err)
	}
	if _, err := scan.RunIncremental(ctx, scan.IncrementalOptions{
		Root: root, Idx: idx, Matcher: matcher, Changed: []string{"apps/api/run.ts"},
	}); err != nil {
		t.Fatalf("RunIncremental: %v", err)
	}
	if got := helperTarget(t, openIndex(t, root)); got != helperFile {
		t.Errorf("incremental rescan bound Helper in %s, want %s", got, helperFile)
	}
}

// A barrel that changes must not leave a stale forward behind: once the lib
// barrel stops re-exporting Helper, the alias no longer reaches it.
func TestTSBarrelEditReplacesItsForwards(t *testing.T) {
	root := t.TempDir()
	writeBarrelRepo(t, root)
	ctx := context.Background()
	if _, err := scan.Run(ctx, quietOpts(root)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	writeFile(t, filepath.Join(root, "libs/util/src/lib/index.ts"), "export const nothing = 1;\n")
	writeFile(t, filepath.Join(root, "apps/api/run.ts"), tsCaller+"// edited\n")
	if _, err := scan.Run(ctx, quietOpts(root)); err != nil {
		t.Fatalf("rescan: %v", err)
	}
	var n int
	if err := openIndex(t, root).QueryRow(`
		SELECT count(*) FROM sense_edges e
		JOIN sense_symbols s ON e.source_id = s.id
		JOIN sense_symbols tg ON e.target_id = tg.id
		JOIN sense_files f ON tg.file_id = f.id
		WHERE s.qualified = 'run' AND f.path = ? AND e.confidence = 1.0`, helperFile).Scan(&n); err != nil {
		t.Fatalf("edge query: %v", err)
	}
	if n != 0 {
		t.Errorf("stale barrel forward still binds run -> Helper in %s at 1.0", helperFile)
	}
}
