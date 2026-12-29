package scan_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/ignore"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/sqlite"
)

// billingFixture is a small Ruby project: a class with a method, a caller in
// another file, and a spec whose call sits outside any method, so it is stored
// as a file-level edge (no source symbol).
var billingFixture = map[string]string{
	"lib/gateway.rb": "class Gateway\n  def pay\n  end\nend\n",
	"lib/billing.rb": "class Billing\n  def charge\n    Gateway.new.pay\n  end\n\n  def refund\n    Gateway.new.pay\n  end\nend\n",
	"app/order.rb":   "class Order\n  def checkout\n    Billing.new.charge\n  end\nend\n",
	"spec/billing_spec.rb": "RSpec.describe Billing do\n  it \"charges\" do\n" +
		"    Billing.new.charge\n  end\nend\n",
}

// billingAfterEdits is the same project after a rename (charge -> bill, every
// caller updated), a removed call (refund no longer pays) and a spec edit.
var billingAfterEdits = map[string]string{
	"lib/gateway.rb": "class Gateway\n  def pay\n  end\nend\n",
	"lib/billing.rb": "class Billing\n  def bill\n    Gateway.new.pay\n  end\n\n  def refund\n  end\nend\n",
	"app/order.rb":   "class Order\n  def checkout\n    Billing.new.bill\n  end\nend\n",
	"spec/billing_spec.rb": "RSpec.describe Billing do\n  it \"bills\" do\n" +
		"    Billing.new.bill\n  end\nend\n# edited\n",
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		writeFile(t, filepath.Join(root, rel), body)
	}
}

func openSnapshotDB(t *testing.T, root string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatalf("open index: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// indexSnapshot renders the index's symbols and edges by name, never by id,
// so two indexes of the same tree compare equal however they were built.
func indexSnapshot(t *testing.T, root string) string {
	t.Helper()
	db := openSnapshotDB(t, root)
	var rows []string
	collect := func(q string) {
		r, err := db.Query(q)
		if err != nil {
			t.Fatalf("snapshot query: %v", err)
		}
		defer func() { _ = r.Close() }()
		for r.Next() {
			var a, b, c, d string
			if err := r.Scan(&a, &b, &c, &d); err != nil {
				t.Fatalf("snapshot scan: %v", err)
			}
			rows = append(rows, fmt.Sprintf("%s|%s|%s|%s", a, b, c, d))
		}
		if err := r.Err(); err != nil {
			t.Fatalf("snapshot rows: %v", err)
		}
	}
	collect(`SELECT 'symbol', f.path, s.qualified, s.line_start || '-' || s.line_end
		FROM sense_symbols s JOIN sense_files f ON f.id = s.file_id`)
	collect(`SELECT 'edge ' || e.kind, f.path, coalesce(src.qualified, '<file>'),
			tgt.qualified || '@' || coalesce(e.line, 0)
		FROM sense_edges e
		JOIN sense_files f ON f.id = e.file_id
		JOIN sense_symbols tgt ON tgt.id = e.target_id
		LEFT JOIN sense_symbols src ON src.id = e.source_id`)
	sort.Strings(rows)
	return strings.Join(rows, "\n")
}

func symbolID(t *testing.T, root, qualified string) int64 {
	t.Helper()
	var id int64
	err := openSnapshotDB(t, root).QueryRow(
		`SELECT id FROM sense_symbols WHERE qualified = ?`, qualified).Scan(&id)
	if err != nil {
		t.Fatalf("symbol %q: %v", qualified, err)
	}
	return id
}

func callerCount(t *testing.T, root, target string) int {
	t.Helper()
	var n int
	err := openSnapshotDB(t, root).QueryRow(`
		SELECT count(*) FROM sense_edges e
		JOIN sense_symbols s ON s.id = e.target_id
		WHERE s.qualified = ? AND e.kind = 'calls'`, target).Scan(&n)
	if err != nil {
		t.Fatalf("callers of %q: %v", target, err)
	}
	return n
}

func mustScan(t *testing.T, root string) {
	t.Helper()
	if _, err := scan.Run(context.Background(), quietOpts(root)); err != nil {
		t.Fatalf("scan: %v", err)
	}
}

// A rescan after edits must leave the index exactly as a fresh scan of the
// edited tree would: no renamed-away method, no removed call, no duplicated
// file-level edge.
func TestRescanMatchesFreshScan(t *testing.T) {
	t.Parallel()
	edited := t.TempDir()
	writeTree(t, edited, billingFixture)
	mustScan(t, edited)
	for i := 0; i < 3; i++ {
		writeFile(t, filepath.Join(edited, "spec/billing_spec.rb"),
			billingFixture["spec/billing_spec.rb"]+strings.Repeat("# touch\n", i+1))
		mustScan(t, edited)
	}
	writeTree(t, edited, billingAfterEdits)
	mustScan(t, edited)

	fresh := t.TempDir()
	writeTree(t, fresh, billingAfterEdits)
	mustScan(t, fresh)

	got, want := indexSnapshot(t, edited), indexSnapshot(t, fresh)
	if got != want {
		t.Errorf("rescanned index differs from a fresh scan\n--- rescanned\n%s\n--- fresh\n%s", got, want)
	}
}

// The incremental path (sense mcp, sense scan --watch) must replace a changed
// file's rows the same way.
func TestIncrementalRescanMatchesFreshScan(t *testing.T) {
	t.Parallel()
	edited := t.TempDir()
	writeTree(t, edited, billingFixture)
	mustScan(t, edited)
	writeTree(t, edited, billingAfterEdits)

	ctx := context.Background()
	adapter, err := sqlite.Open(ctx, filepath.Join(edited, ".sense", "index.db"))
	if err != nil {
		t.Fatalf("open adapter: %v", err)
	}
	matcher, err := ignore.Build(edited, nil)
	if err != nil {
		t.Fatalf("build matcher: %v", err)
	}
	for _, rel := range []string{"lib/billing.rb", "app/order.rb", "spec/billing_spec.rb"} {
		_, err = scan.RunIncremental(ctx, scan.IncrementalOptions{
			Root: edited, Idx: adapter, Matcher: matcher, MaxFileSizeKB: 512,
			Output: io.Discard, Warnings: &bytes.Buffer{}, Changed: []string{rel},
		})
		if err != nil {
			t.Fatalf("RunIncremental %s: %v", rel, err)
		}
	}
	_ = adapter.Close()

	fresh := t.TempDir()
	writeTree(t, fresh, billingAfterEdits)
	mustScan(t, fresh)

	got, want := indexSnapshot(t, edited), indexSnapshot(t, fresh)
	if got != want {
		t.Errorf("incremental index differs from a fresh scan\n--- incremental\n%s\n--- fresh\n%s", got, want)
	}
}

// A half-written save must not remove symbols: callers in untouched files
// would lose their edges until those files change. Once the file is fixed,
// the symbol keeps its id and its callers.
func TestBrokenSaveKeepsSymbolsAndCallers(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, billingFixture)
	mustScan(t, root)
	id := symbolID(t, root, "Billing#charge")
	if n := callerCount(t, root, "Billing#charge"); n == 0 {
		t.Fatal("fixture: Billing#charge has no callers")
	}

	writeFile(t, filepath.Join(root, "lib/billing.rb"), "class Billing\n  def (\n")
	mustScan(t, root)
	if got := symbolID(t, root, "Billing#charge"); got != id {
		t.Errorf("broken save: Billing#charge id = %d, want %d", got, id)
	}
	if n := callerCount(t, root, "Billing#charge"); n == 0 {
		t.Error("broken save cut the callers of Billing#charge")
	}

	writeFile(t, filepath.Join(root, "lib/billing.rb"), billingFixture["lib/billing.rb"])
	mustScan(t, root)
	if got := symbolID(t, root, "Billing#charge"); got != id {
		t.Errorf("after fix: Billing#charge id = %d, want %d", got, id)
	}
	if n := callerCount(t, root, "Billing#charge"); n == 0 {
		t.Error("after fix: Billing#charge lost its callers")
	}
}

// A full scan stamps stale_pruning, which sense doctor reads to tell an
// index built by an older binary (rescans that kept removed code) from one
// that is clean.
func TestFullScanStampsStalePruning(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, billingFixture)
	mustScan(t, root)
	var v string
	err := openSnapshotDB(t, root).QueryRow(
		`SELECT value FROM sense_meta WHERE key = 'stale_pruning'`).Scan(&v)
	if err != nil || v != "1" {
		t.Errorf("stale_pruning = %q, %v; want 1", v, err)
	}
}
