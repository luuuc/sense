package scan_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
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
	t.Parallel()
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
	t.Parallel()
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

// `import Button from './Button'; export default Button` passes a component on.
// The folder's importer may call it anything, and so may a barrel above it.
func TestDefaultExportOfAnImportIsForwarded(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"ui/button/Button.ts":  "export default function Button() {}\nexport const size = () => 1\n",
		"ui/button/index.ts":   "import Button from './Button'\nexport default Button\n",
		"ui/index.ts":          "export { default as UiButton } from './button'\nexport * from './button'\nexport * from './card'\nexport { default as UiCard } from './card'\n",
		"ui/card/index.ts":     "export { default } from './Card'\n",
		"ui/card/Card.ts":      "import { size } from '../button/Button'\nexport default function UiCard() { size() }\n",
		"other/a.ts":           "export function Button() {}\nexport function UiButton() {}\nexport function UiCard() {}\nexport function Nothing() {}\n",
		"other/b.ts":           "export function Nothing() {}\n",
		"app/barrel.ts":        "import { UiButton } from '../ui'\nexport const viaBarrel = () => UiButton()\n",
		"app/card.ts":          "import { UiCard } from '../ui'\nexport const viaDefault = () => UiCard()\n",
		"app/folder.ts":        "import Button from '../ui/button'\nexport const viaFolder = () => Button()\n",
		"app/not_a_default.ts": "import { Nothing } from '../ui'\nexport const star = () => Nothing()\n",
	})
	check := func() {
		t.Helper()
		for file, want := range map[string]string{
			"app/barrel.ts": "viaBarrel calls ui/button/Button.ts Button 1.0",
			"app/card.ts":   "viaDefault calls ui/card/Card.ts UiCard 1.0",
			"app/folder.ts": "viaFolder calls ui/button/Button.ts Button 1.0",
		} {
			if got := fileLinks(t, root, file); !slices.Contains(got, want) {
				t.Errorf("%s reaches %q, want %q", file, got, want)
			}
		}
		for _, l := range fileLinks(t, root, "app/not_a_default.ts") {
			if strings.Contains(l, "ui/button") {
				t.Errorf("`export *` must leave the default out: %s", l)
			}
		}
	}
	mustScan(t, root)
	check()

	writeTree(t, root, map[string]string{"ui/button/index.ts": "export const other = 1\n"})
	mustScan(t, root)
	writeTree(t, root, map[string]string{"ui/button/index.ts": "import Button from './Button'\nexport default Button\n"})
	mustScan(t, root)
	check()
}
