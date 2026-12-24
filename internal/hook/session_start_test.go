package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/freshen"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/sqlite"
	"github.com/luuuc/sense/internal/summary"
)

func TestHandleSessionStartQueryErrors(t *testing.T) {
	dir := indexedDir(t)
	dbPath := filepath.Join(dir, ".sense", "index.db")
	ctx := context.Background()
	adapter, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adapter.Close() }()

	// Drop sense_symbols to trigger the first query error.
	if _, err := adapter.DB().ExecContext(ctx, `DROP TABLE sense_symbols`); err != nil {
		t.Fatal(err)
	}
	result, err := handleSessionStart(ctx, nil, adapter, dir)
	if err == nil {
		t.Errorf("expected error when sense_symbols table missing, got result: %v", result)
	}
}

func TestHandleSessionStartEdgeQueryError(t *testing.T) {
	dir := indexedDir(t)
	dbPath := filepath.Join(dir, ".sense", "index.db")
	ctx := context.Background()
	adapter, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adapter.Close() }()

	// Drop sense_edges to trigger the second query error.
	if _, err := adapter.DB().ExecContext(ctx, `DROP TABLE sense_edges`); err != nil {
		t.Fatal(err)
	}
	result, err := handleSessionStart(ctx, nil, adapter, dir)
	if err == nil {
		t.Errorf("expected error when sense_edges table missing, got result: %v", result)
	}
}

func TestHandleSessionStartLangQueryError(t *testing.T) {
	dir := indexedDir(t)
	dbPath := filepath.Join(dir, ".sense", "index.db")
	ctx := context.Background()
	adapter, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adapter.Close() }()

	// Rename sense_files to trigger the language query error
	// (symbols still exist so we get past the symbolCount check).
	if _, err := adapter.DB().ExecContext(ctx, `ALTER TABLE sense_files RENAME TO sense_files_bak`); err != nil {
		t.Fatal(err)
	}
	result, err := handleSessionStart(ctx, nil, adapter, dir)
	if err == nil {
		t.Errorf("expected error when sense_files table missing, got result: %v", result)
	}
}

func TestCheckFreshnessCurrent(t *testing.T) {
	dir := indexedDir(t)
	dbPath := filepath.Join(dir, ".sense", "index.db")
	ctx := context.Background()
	adapter, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adapter.Close() }()

	result := checkFreshness(ctx, adapter.DB(), dir)
	if result != "Index is current." {
		t.Errorf("expected fresh index, got %q", result)
	}
}

func TestCheckFreshnessStale(t *testing.T) {
	dir := indexedDir(t)
	dbPath := filepath.Join(dir, ".sense", "index.db")
	ctx := context.Background()
	adapter, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adapter.Close() }()

	// Touch the source file to make it newer than the scan.
	goFile := filepath.Join(dir, "main.go")
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(goFile, future, future); err != nil {
		t.Fatal(err)
	}

	result := checkFreshness(ctx, adapter.DB(), dir)
	if !strings.Contains(result, "stale") {
		t.Errorf("expected stale result, got %q", result)
	}
	if !strings.Contains(result, "1 modified") {
		t.Errorf("expected 1 modified file, got %q", result)
	}
}

func TestCheckFreshnessDeletedFile(t *testing.T) {
	dir := indexedDir(t)
	dbPath := filepath.Join(dir, ".sense", "index.db")
	ctx := context.Background()
	adapter, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adapter.Close() }()

	if err := os.Remove(filepath.Join(dir, "main.go")); err != nil {
		t.Fatal(err)
	}

	result := checkFreshness(ctx, adapter.DB(), dir)
	if !strings.Contains(result, "stale") {
		t.Errorf("expected stale result for deleted file, got %q", result)
	}
	if !strings.Contains(result, "removed") {
		t.Errorf("expected 'removed' in result, got %q", result)
	}
}

func TestCheckFreshnessMissingIndex(t *testing.T) {
	dir := indexedDir(t)
	dbPath := filepath.Join(dir, ".sense", "index.db")
	ctx := context.Background()
	adapter, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adapter.Close() }()

	// Drop sense_files to simulate missing table.
	if _, err := adapter.DB().ExecContext(ctx, `DROP TABLE sense_files`); err != nil {
		t.Fatal(err)
	}

	result := checkFreshness(ctx, adapter.DB(), dir)
	if result != "" {
		t.Errorf("expected empty string on error, got %q", result)
	}
}

func TestSessionStartIncludesFreshness(t *testing.T) {
	dir := indexedDir(t)
	var buf bytes.Buffer
	code := Run("session-start", dir, strings.NewReader("{}"), &buf)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	var resp map[string]string
	if err := json.Unmarshal(buf.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	msg := resp["message"]
	if !strings.Contains(msg, "Index is current.") && !strings.Contains(msg, "Index is stale") {
		t.Errorf("message should contain freshness info, got: %q", msg)
	}
}

func TestSessionStartNoSenseStatusInstruction(t *testing.T) {
	dir := indexedDir(t)
	var buf bytes.Buffer
	code := Run("session-start", dir, strings.NewReader("{}"), &buf)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	var resp map[string]string
	if err := json.Unmarshal(buf.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	msg := resp["message"]
	if strings.Contains(msg, "sense_status\"") {
		t.Error("tool hint should not include sense_status")
	}
	if !strings.Contains(msg, "no need to call sense_status") {
		t.Error("message should steer the LLM away from a wasted sense_status call")
	}
}

func TestSessionStartEmptyIndex(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, ".sense", "index.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	adapter, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	stampFinishedScan(t, adapter) // a finished scan that found no symbols
	_ = adapter.Close()

	var buf bytes.Buffer
	code := Run("session-start", dir, strings.NewReader("{}"), &buf)
	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if buf.String() != "{}\n" {
		t.Errorf("empty index should produce {}, got %q", buf.String())
	}
}

func TestFormatScanAge(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		input string
		want  string
	}{
		{now.Add(-30 * time.Second).Format(time.RFC3339Nano), "just now"},
		{now.Add(-5 * time.Minute).Format(time.RFC3339Nano), "5m0s ago"},
		{"", "unknown"},
		{"not-a-date", "unknown"},
	}
	for _, tc := range cases {
		got := formatScanAge(tc.input, now)
		if got != tc.want {
			t.Errorf("formatScanAge(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestSessionStartPopulated(t *testing.T) {
	dir := indexedDir(t)
	var buf bytes.Buffer
	code := Run("session-start", dir, strings.NewReader("{}"), &buf)
	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if buf.String() == "{}\n" {
		t.Error("populated index should produce a message, not {}")
	}
	var resp map[string]string
	if err := json.Unmarshal(buf.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if msg := resp["message"]; msg == "" {
		t.Error("message field is empty")
	} else if !strings.Contains(msg, "symbols") {
		t.Errorf("message should mention symbols: %q", msg)
	}
}

func TestSessionStartWithSummary(t *testing.T) {
	dir := indexedDir(t)
	summaryPath := filepath.Join(dir, ".sense", "summary.md")
	if err := os.WriteFile(summaryPath, []byte("# Test Summary\nThis is a test project.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	code := Run("session-start", dir, strings.NewReader("{}"), &buf)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	var resp map[string]string
	if err := json.Unmarshal(buf.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	msg := resp["message"]
	if !strings.Contains(msg, "--- Codebase Summary ---") {
		t.Error("message should contain summary start marker")
	}
	if !strings.Contains(msg, "--- End Summary ---") {
		t.Error("message should contain summary end marker")
	}
	if !strings.Contains(msg, "# Test Summary") {
		t.Error("message should contain summary content")
	}
}

func TestSessionStartWithoutSummary(t *testing.T) {
	dir := indexedDir(t)
	summaryPath := filepath.Join(dir, ".sense", "summary.md")
	_ = os.Remove(summaryPath)

	var buf bytes.Buffer
	code := Run("session-start", dir, strings.NewReader("{}"), &buf)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	var resp map[string]string
	if err := json.Unmarshal(buf.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	msg := resp["message"]
	if strings.Contains(msg, "--- Codebase Summary ---") {
		t.Error("message should not contain summary markers when file is absent")
	}
	if !strings.Contains(msg, "symbols") {
		t.Error("message should still contain index stats")
	}
}

func TestSessionStartWithSummaryNoTrailingNewline(t *testing.T) {
	dir := indexedDir(t)
	summaryPath := filepath.Join(dir, ".sense", "summary.md")
	if err := os.WriteFile(summaryPath, []byte("# Summary\nNo trailing newline"), 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	code := Run("session-start", dir, strings.NewReader("{}"), &buf)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	var resp map[string]string
	if err := json.Unmarshal(buf.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	msg := resp["message"]
	if !strings.Contains(msg, "No trailing newline\n--- End Summary ---") {
		t.Errorf("summary without trailing newline should get one added before end marker, got: %q", msg)
	}
}

func TestSessionStartWithEmptySummary(t *testing.T) {
	dir := indexedDir(t)
	summaryPath := filepath.Join(dir, ".sense", "summary.md")
	if err := os.WriteFile(summaryPath, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	code := Run("session-start", dir, strings.NewReader("{}"), &buf)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	var resp map[string]string
	if err := json.Unmarshal(buf.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	msg := resp["message"]
	if strings.Contains(msg, "--- Codebase Summary ---") {
		t.Error("message should not contain summary markers when file is empty")
	}
	if !strings.Contains(msg, "symbols") {
		t.Error("message should still contain index stats")
	}
}

// TestSessionStartReconcilesDrift verifies the session-start hook catches
// up on drift that happened while no watcher was running: an out-of-band
// edit before the first query is reflected after the hook runs.
func TestSessionStartReconcilesDrift(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"),
		[]byte("package main\n\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := scan.Run(ctx, scan.Options{Root: dir, Output: io.Discard, Warnings: io.Discard}); err != nil {
		t.Fatalf("scan: %v", err)
	}

	// Edit out of band, as if the editor were closed during the change.
	if err := os.WriteFile(filepath.Join(dir, "main.go"),
		[]byte("package main\n\nfunc Hello() {}\n\nfunc Goodbye() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	adapter, err := sqlite.Open(ctx, filepath.Join(dir, ".sense", "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adapter.Close() }()

	var before int
	_ = adapter.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sense_symbols WHERE name = 'Goodbye'`).Scan(&before)
	if before != 0 {
		t.Fatal("Goodbye should be absent before the hook runs")
	}

	if _, err := handleSessionStart(ctx, nil, adapter, dir); err != nil {
		t.Fatalf("handleSessionStart: %v", err)
	}

	var after int
	if err := adapter.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sense_symbols WHERE name = 'Goodbye'`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after == 0 {
		t.Error("session-start reconcile should have indexed the out-of-band edit")
	}
}

// TestSessionStartSkipsReconcileWhenLockHeld verifies the hook defers to a
// running server: when the writer lock is held, the hook does not reconcile.
func TestSessionStartSkipsReconcileWhenLockHeld(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"),
		[]byte("package main\n\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := scan.Run(ctx, scan.Options{Root: dir, Output: io.Discard, Warnings: io.Discard}); err != nil {
		t.Fatalf("scan: %v", err)
	}

	// Simulate a running server holding the writer lock.
	release, ok := freshen.AcquireWriterLock(dir)
	if !ok {
		t.Fatal("test setup: should acquire lock")
	}
	defer release()

	if err := os.WriteFile(filepath.Join(dir, "main.go"),
		[]byte("package main\n\nfunc Hello() {}\n\nfunc Goodbye() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	adapter, err := sqlite.Open(ctx, filepath.Join(dir, ".sense", "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adapter.Close() }()

	if _, err := handleSessionStart(ctx, nil, adapter, dir); err != nil {
		t.Fatalf("handleSessionStart: %v", err)
	}

	var after int
	_ = adapter.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sense_symbols WHERE name = 'Goodbye'`).Scan(&after)
	if after != 0 {
		t.Error("hook should not reconcile while another process holds the writer lock")
	}
}

// An agent that starts before the first scan finishes must not be told the
// Sense tools are callable now. With no index file yet, or one a scan has
// created but not finished, session-start says the index is being built.
func TestSessionStartSaysIndexIsBeingBuilt(t *testing.T) {
	t.Setenv("SENSE_BENCH", "")
	cases := map[string]func(t *testing.T, dir string){
		"no index yet": func(*testing.T, string) {},
		"scan still running": func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Join(dir, ".sense"), 0o755); err != nil {
				t.Fatal(err)
			}
			a, err := sqlite.Open(context.Background(), filepath.Join(dir, ".sense", "index.db"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.DB().Exec(`INSERT INTO sense_files (path, language, hash, symbols, indexed_at) VALUES ('main.go', 'go', 'h', 1, '2026-01-01T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			_ = a.Close()
		},
	}
	for name, prepare := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			prepare(t, dir)

			var out bytes.Buffer
			Run("session-start", dir, strings.NewReader("{}"), &out)

			var resp messageResponse
			if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
				t.Fatalf("parse %q: %v", out.String(), err)
			}
			if !strings.Contains(resp.Message, "being built") || strings.Contains(resp.Message, "callable now") {
				t.Errorf("message = %q, want 'being built' and no 'callable now'", resp.Message)
			}
		})
	}
}

// An edit leaves summary.md alone. The next session start builds it, even while
// a running server holds the writer lock.
func TestSessionStartBuildsAnOutdatedSummary(t *testing.T) {
	for name, locked := range map[string]bool{"no server": false, "server running": true} {
		t.Run(name, func(t *testing.T) {
			dir := indexedDir(t)
			path := filepath.Join(dir, ".sense", "summary.md")
			if err := os.WriteFile(path, []byte("old summary\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "added.go"), []byte("package main\n\nfunc Added() {}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			adapter, err := sqlite.Open(ctx, filepath.Join(dir, ".sense", "index.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = adapter.Close() }()
			if _, err := scan.RunIncremental(ctx, scan.IncrementalOptions{
				Root: dir, Idx: adapter, MaxFileSizeKB: 512, Warnings: io.Discard, Changed: []string{"added.go"},
			}); err != nil {
				t.Fatal(err)
			}
			if text, _ := os.ReadFile(path); string(text) != "old summary\n" {
				t.Fatalf("the edit rebuilt the summary: %q", text)
			}
			if locked {
				release, ok := freshen.AcquireWriterLock(dir)
				if !ok {
					t.Fatal("test setup: should acquire lock")
				}
				defer release()
			}

			var buf bytes.Buffer
			Run("session-start", dir, strings.NewReader("{}"), &buf)
			if out := buf.String(); strings.Contains(out, "old summary") || !strings.Contains(out, "# Codebase Summary") {
				t.Errorf("session start shows the old summary: %s", out)
			}
		})
	}
}

// A summary that cannot be built costs the session nothing but its freshness:
// the message still comes, with the old one.
func TestSessionStartShowsTheOldSummaryWhenANewOneFails(t *testing.T) {
	dir := indexedDir(t)
	path := filepath.Join(dir, ".sense", "summary.md")
	if err := os.WriteFile(path, []byte("old summary\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	adapter, err := sqlite.Open(ctx, filepath.Join(dir, ".sense", "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adapter.Close() }()
	if err := summary.MarkOutdated(ctx, adapter); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.DB().Exec(`UPDATE sense_symbols SET line_start = 'damaged'`); err != nil {
		t.Fatal(err)
	}
	if err := summary.Refresh(ctx, adapter, t.TempDir(), dir); err == nil {
		t.Fatal("test setup: the summary can be built")
	}

	var buf bytes.Buffer
	Run("session-start", dir, strings.NewReader("{}"), &buf)
	if out := buf.String(); !strings.Contains(out, "Sense index:") || !strings.Contains(out, "old summary") {
		t.Errorf("session start = %q, want the message with the old summary", out)
	}
}
