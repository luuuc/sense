package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/freshen"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/scan/scantest"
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

// What changed while no session ran is in the index before the first query.
func TestSessionStartCatchesUpWithTheFiles(t *testing.T) {
	repo := scantest.NewRepo(t, map[string]string{
		"main.go": "package main\n\nfunc Hello() {}\n",
		"gone.go": "package main\n\nfunc Gone() {}\n",
	})
	repo.Scan(scan.Options{})
	repo.Write("main.go", "package main\n\nfunc Goodbye() {}\n")
	repo.Write("new/new.go", "package added\n\nfunc Added() {}\n")
	if err := os.Remove(filepath.Join(repo.Root, "gone.go")); err != nil {
		t.Fatal(err)
	}

	Run("session-start", repo.Root, strings.NewReader("{}"), io.Discard)

	adapter, err := sqlite.Open(context.Background(), filepath.Join(repo.Root, ".sense", "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adapter.Close() }()
	var names string
	if err := adapter.DB().QueryRow(`SELECT group_concat(name, ' ') FROM (SELECT name FROM sense_symbols ORDER BY name)`).Scan(&names); err != nil {
		t.Fatal(err)
	}
	if names != "Added Goodbye" {
		t.Errorf("symbols = %q, want \"Added Goodbye\"", names)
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
// a server is running.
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
				release, err := freshen.HoldSession(dir)
				if err != nil {
					t.Fatal(err)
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

func TestSessionStartSaysWhenTheIndexIsBehind(t *testing.T) {
	late := context.DeadlineExceeded
	for _, tc := range []struct {
		err    error
		behind int
		want   string
	}{
		{nil, 0, "Index is current."},
		{late, 57, "up to 57 file(s) behind"},
		{late, -1, "may be behind"},
	} {
		if got := freshnessText(tc.err, tc.behind); !strings.Contains(got, tc.want) {
			t.Errorf("freshnessText(%v, %d) = %q, want %q in it", tc.err, tc.behind, got, tc.want)
		}
	}

	// More files changed than the hook takes on.
	dir := indexedDir(t)
	Run("session-start", dir, strings.NewReader("{}"), io.Discard)
	for i := range maxCatchUpFiles + 1 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("new%d.go", i)), []byte("package main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	Run("session-start", dir, strings.NewReader("{}"), &out)
	if !strings.Contains(out.String(), fmt.Sprintf("up to %d file(s) behind", maxCatchUpFiles+1)) || !strings.Contains(out.String(), " 1 languages (go)") {
		t.Errorf("message = %s, want that the index is behind", out.String())
	}
}
