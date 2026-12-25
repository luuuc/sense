package mcpserver_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/scan"
)

func copyGoFiles(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != from && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(to, rel)), 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), text, 0o600)
	})
	if err != nil {
		t.Fatalf("copy the code: %v", err)
	}
}

// TestMCPIntegration spawns `sense mcp` as a subprocess, sends
// initialize + one tools/call per tool, and asserts valid responses.
// The test scans a copy of the Sense repo itself in a tempdir so there is
// real data behind the handlers.
func TestMCPIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("MCP integration: builds binary + scans repo; run without -short")
	}

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}

	// Build the binary.
	binPath := filepath.Join(t.TempDir(), "sense")
	build := exec.Command("go", "build", "-o", binPath, "./cmd/sense")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	// Scan a copy of the code: the server compares the index with its folder.
	projectDir := t.TempDir()
	copyGoFiles(t, repoRoot, projectDir)
	ctx := context.Background()
	res, err := scan.Run(ctx, scan.Options{
		Root:     projectDir,
		Output:   &bytes.Buffer{},
		Warnings: io.Discard,
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if res.Symbols == 0 {
		t.Fatal("scan produced no symbols")
	}
	t.Logf("scanned %d symbols, %d edges", res.Symbols, res.Edges)

	// Start the MCP server subprocess.
	cmd := exec.Command(binPath, "mcp", "--dir", projectDir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	reader := bufio.NewReader(stdout)
	id := 0

	send := func(method string, params any) map[string]any {
		t.Helper()
		id++
		msg := map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  method,
		}
		if params != nil {
			msg["params"] = params
		}
		raw, _ := json.Marshal(msg)
		if _, err := fmt.Fprintf(stdin, "%s\n", raw); err != nil {
			t.Fatalf("write %s: %v", method, err)
		}
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read response for %s: %v", method, err)
		}
		var resp map[string]any
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("unmarshal %s response: %v\nraw: %s", method, err, line)
		}
		return resp
	}

	// 1. Initialize
	resp := send("initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "test",
			"version": "0.0.1",
		},
	})
	if resp["error"] != nil {
		t.Fatalf("initialize error: %v", resp["error"])
	}

	// Send initialized notification (no response expected for notifications).
	notif, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	})
	_, _ = fmt.Fprintf(stdin, "%s\n", notif)

	// 2. tools/call: sense_graph
	t.Run("sense_graph", func(t *testing.T) {
		resp := send("tools/call", map[string]any{
			"name":      "sense_graph",
			"arguments": map[string]any{"symbol": "extract.Register"},
		})
		assertToolResult(t, resp, "sense_graph")
		text := extractToolText(t, resp)

		var graph struct {
			Symbol struct {
				Name string `json:"name"`
				Kind string `json:"kind"`
				File string `json:"file"`
			} `json:"symbol"`
			Edges struct {
				CalledBy []any `json:"called_by"`
			} `json:"edges"`
			Freshness *struct {
				IndexAgeSeconds *int64 `json:"index_age_seconds"`
				StaleFilesSeen  *int   `json:"stale_files_seen"`
			} `json:"freshness"`
			NextSteps []struct {
				Tool   string         `json:"tool"`
				Args   map[string]any `json:"args,omitempty"`
				Reason string         `json:"reason"`
			} `json:"next_steps"`
		}
		if err := json.Unmarshal([]byte(text), &graph); err != nil {
			t.Fatalf("parse graph JSON: %v\n%s", err, text)
		}
		if graph.Symbol.Name != "Register" {
			t.Errorf("symbol.name = %q, want Register", graph.Symbol.Name)
		}
		if graph.Symbol.Kind != "function" {
			t.Errorf("symbol.kind = %q, want function", graph.Symbol.Kind)
		}
		if !strings.Contains(graph.Symbol.File, "internal/extract") {
			t.Errorf("symbol.file = %q, want path containing internal/extract", graph.Symbol.File)
		}
		if len(graph.Edges.CalledBy) < 5 {
			t.Errorf("called_by has %d entries, want >= 5 (one per extractor)", len(graph.Edges.CalledBy))
		}
		if graph.Freshness == nil {
			t.Error("freshness block missing")
		} else if graph.Freshness.IndexAgeSeconds == nil {
			t.Error("freshness.index_age_seconds missing")
		}
		if graph.NextSteps == nil {
			t.Error("next_steps missing from graph response")
		}
		if len(graph.Edges.CalledBy) >= 5 && len(graph.NextSteps) == 0 {
			t.Error("expected blast hint for symbol with ≥5 callers")
		}
	})

	// 2b. sense_graph direction=callers defaults to depth=2
	t.Run("sense_graph_callers_depth_default", func(t *testing.T) {
		resp := send("tools/call", map[string]any{
			"name":      "sense_graph",
			"arguments": map[string]any{"symbol": "extract.Register", "direction": "callers"},
		})
		assertToolResult(t, resp, "sense_graph")
		text := extractToolText(t, resp)

		var graph struct {
			Layers []struct {
				Depth int `json:"depth"`
			} `json:"layers"`
		}
		if err := json.Unmarshal([]byte(text), &graph); err != nil {
			t.Fatalf("parse graph JSON: %v\n%s", err, text)
		}
		if len(graph.Layers) == 0 {
			t.Fatal("direction=callers with no explicit depth should default to depth=2 and produce layers")
		}
		found := false
		for _, l := range graph.Layers {
			if l.Depth == 2 {
				found = true
			}
		}
		if !found {
			t.Error("expected a layer at depth=2 for callers default")
		}
	})

	// 2c. sense_graph direction=callees defaults to depth=1 (no layers)
	t.Run("sense_graph_callees_depth_default", func(t *testing.T) {
		resp := send("tools/call", map[string]any{
			"name":      "sense_graph",
			"arguments": map[string]any{"symbol": "extract.Register", "direction": "callees"},
		})
		assertToolResult(t, resp, "sense_graph")
		text := extractToolText(t, resp)

		var graph struct {
			Layers []struct {
				Depth int `json:"depth"`
			} `json:"layers"`
		}
		if err := json.Unmarshal([]byte(text), &graph); err != nil {
			t.Fatalf("parse graph JSON: %v\n%s", err, text)
		}
		if len(graph.Layers) != 0 {
			t.Errorf("direction=callees with no explicit depth should default to depth=1 (no layers), got %d layers", len(graph.Layers))
		}
	})

	// 3. tools/call: sense_blast
	t.Run("sense_blast", func(t *testing.T) {
		resp := send("tools/call", map[string]any{
			"name":      "sense_blast",
			"arguments": map[string]any{"symbol": "extract.Register"},
		})
		assertToolResult(t, resp, "sense_blast")
		text := extractToolText(t, resp)

		var blastResp struct {
			Symbol        string `json:"symbol"`
			Risk          string `json:"risk"`
			DirectCallers []any  `json:"direct_callers"`
			TotalAffected int    `json:"total_affected"`
			SeenElsewhere *struct {
				Count int `json:"count"`
			} `json:"seen_elsewhere"`
		}
		if err := json.Unmarshal([]byte(text), &blastResp); err != nil {
			t.Fatalf("parse blast JSON: %v\n%s", err, text)
		}
		if blastResp.Symbol == "" {
			t.Error("symbol field empty")
		}
		switch blastResp.Risk {
		case "low", "medium", "high":
		default:
			t.Errorf("risk = %q, want low/medium/high", blastResp.Risk)
		}
		// Earlier subtests already ran sense_graph on extract.Register in this
		// same session, so the call-edge targets are marked seen and this blast
		// collapses them into seen_elsewhere rather than re-dumping them. The
		// radius is unchanged: total_affected still reports the full set, and
		// the enumerated direct callers plus the collapsed count cover it.
		enumerated := len(blastResp.DirectCallers)
		collapsed := 0
		if blastResp.SeenElsewhere != nil {
			collapsed = blastResp.SeenElsewhere.Count
		}
		if blastResp.TotalAffected < 5 {
			t.Errorf("total_affected = %d, want >= 5 (magnitude must survive seen-collapse)", blastResp.TotalAffected)
		}
		if enumerated+collapsed < 5 {
			t.Errorf("direct_callers(%d) + seen_elsewhere(%d) = %d, want >= 5",
				enumerated, collapsed, enumerated+collapsed)
		}
	})

	// 4. tools/call: sense_search (no min_score — regression for B2 blocker)
	t.Run("sense_search_default_min_score", func(t *testing.T) {
		resp := send("tools/call", map[string]any{
			"name":      "sense_search",
			"arguments": map[string]any{"query": "extract register"},
		})
		assertToolResult(t, resp, "sense_search")
		text := extractToolText(t, resp)

		var searchResp struct {
			Results []struct {
				Symbol string  `json:"symbol"`
				Score  float64 `json:"score"`
			} `json:"results"`
		}
		if err := json.Unmarshal([]byte(text), &searchResp); err != nil {
			t.Fatalf("parse search JSON: %v\n%s", err, text)
		}
		if len(searchResp.Results) == 0 {
			t.Fatal("search returned 0 results with default min_score (was 0.5, should be 0.0)")
		}
	})

	// 5. tools/call: sense_status
	t.Run("sense_status", func(t *testing.T) {
		resp := send("tools/call", map[string]any{
			"name":      "sense_status",
			"arguments": map[string]any{},
		})
		assertToolResult(t, resp, "sense_status")
		text := extractToolText(t, resp)

		var status struct {
			Index struct {
				Files   int `json:"files"`
				Symbols int `json:"symbols"`
				Edges   int `json:"edges"`
			} `json:"index"`
			Languages map[string]struct {
				Tier string `json:"tier"`
			} `json:"languages"`
			Freshness struct {
				LastScan        *string `json:"last_scan"`
				IndexAgeSeconds *int64  `json:"index_age_seconds"`
				StaleFilesSeen  *int    `json:"stale_files_seen"`
			} `json:"freshness"`
			NextSteps []struct {
				Tool   string `json:"tool"`
				Reason string `json:"reason"`
			} `json:"next_steps"`
		}
		if err := json.Unmarshal([]byte(text), &status); err != nil {
			t.Fatalf("parse status JSON: %v\n%s", err, text)
		}
		if status.Index.Files == 0 {
			t.Error("index.files == 0")
		}
		if status.Index.Symbols == 0 {
			t.Error("index.symbols == 0")
		}
		goLang, ok := status.Languages["go"]
		if !ok {
			t.Error("languages missing 'go' entry")
		} else if goLang.Tier != "full" {
			t.Errorf("go tier = %q, want full", goLang.Tier)
		}
		if status.Freshness.LastScan == nil {
			t.Error("freshness.last_scan missing")
		}
		if status.Freshness.StaleFilesSeen == nil {
			t.Error("freshness.stale_files_seen missing")
		}
		if status.NextSteps == nil {
			t.Error("next_steps missing from status response")
		}
	})
}

func assertToolResult(t *testing.T, resp map[string]any, tool string) {
	t.Helper()
	if resp["error"] != nil {
		t.Fatalf("%s returned error: %v", tool, resp["error"])
	}
	result, ok := resp["result"]
	if !ok {
		t.Fatalf("%s: no result in response", tool)
	}
	resultMap, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("%s: result is not an object", tool)
	}
	if resultMap["isError"] == true {
		t.Fatalf("%s: tool returned isError=true: %v", tool, resultMap["content"])
	}
}

func extractToolText(t *testing.T, resp map[string]any) string {
	t.Helper()
	result := resp["result"].(map[string]any)
	content, ok := result["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("no content in tool result")
	}
	first := content[0].(map[string]any)
	text, ok := first["text"].(string)
	if !ok {
		t.Fatalf("first content block has no text")
	}
	return text
}
