package mcpserver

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

	"github.com/luuuc/sense/internal/cli"
	"github.com/luuuc/sense/internal/mcpio"
	"github.com/luuuc/sense/internal/metrics"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/profile"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/search"
	"github.com/luuuc/sense/internal/sqlite"
)

// scannedHandlers scans files and returns the handlers of a fresh session on them.
func scannedHandlers(t *testing.T, files map[string]string) *handlers {
	t.Helper()
	ctx, root := context.Background(), t.TempDir()
	for name, body := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := scan.Run(ctx, scan.Options{Root: root, Output: &bytes.Buffer{}, Warnings: io.Discard}); err != nil {
		t.Fatal(err)
	}
	adapter, err := sqlite.Open(ctx, filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	tracker := metrics.NewTracker(adapter.DB())
	t.Cleanup(tracker.Close)
	return &handlers{
		adapter: adapter, db: adapter.DB(), dir: root,
		search: search.NewEngine(adapter, nil, nil), tracker: tracker,
		defaults: profile.DefaultParams(), seenSymbols: map[int64]bool{},
	}
}

// scannedGraph scans files and returns what sense_graph answers for a symbol.
func scannedGraph(t *testing.T, files map[string]string, args map[string]any) mcpio.GraphResponse {
	t.Helper()
	result, err := scannedHandlers(t, files).handleGraph(context.Background(), toolReq(args))
	if err != nil || result.IsError {
		t.Fatalf("handleGraph: %v %s", err, resultText(t, result))
	}
	var resp mcpio.GraphResponse
	if err := json.Unmarshal([]byte(resultText(t, result)), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

// Nothing calls AssetUpdater.update by name: the parent class two levels up
// does, and "0 callers, complete" was read as unused. UserUpdater.sync runs the
// method its own class inherits.
func TestGraphOnAnOverrideShowsTheParentClassCallers(t *testing.T) {
	resp := scannedGraph(t, map[string]string{
		"Updater.java":      "package shop;\npublic abstract class Updater {\n  public void run() { update(); }\n  protected void update() { }\n}\n",
		"PagedUpdater.java": "package shop;\npublic abstract class PagedUpdater extends Updater { }\n",
		"AssetUpdater.java": "package shop;\npublic class AssetUpdater extends PagedUpdater {\n  protected void update() { }\n}\n",
		"UserUpdater.java":  "package shop;\npublic class UserUpdater extends Updater {\n  public void sync() { update(); }\n}\n",
	}, map[string]any{"symbol": "AssetUpdater.update", "direction": "callers"})
	if len(resp.DispatchInferred) != 1 {
		t.Fatalf("dispatch_inferred = %+v, want Updater.run alone", resp.DispatchInferred)
	}
	if got := resp.DispatchInferred[0]; got.Symbol != "Updater.run" || got.Via != "Updater.update" || got.Ref != "Updater.java:3" {
		t.Errorf("got %+v, want Updater.run via Updater.update at Updater.java:3", got)
	}
}

// A wrapper calls the same method on what it wraps, through the interface: that
// may run DiskRepo.find, unlike a super call.
func TestGraphKeepsAWrapperCallingThroughTheInterface(t *testing.T) {
	resp := scannedGraph(t, map[string]string{
		"Repo.java":       "package shop;\npublic interface Repo { void find(); }\n",
		"DiskRepo.java":   "package shop;\npublic class DiskRepo implements Repo {\n  public void find() { }\n}\n",
		"CachedRepo.java": "package shop;\npublic class CachedRepo implements Repo {\n  private Repo inner;\n  public void find() { inner.find(); }\n}\n",
	}, map[string]any{"symbol": "DiskRepo.find", "direction": "callers"})
	if len(resp.DispatchInferred) != 1 || resp.DispatchInferred[0].Symbol != "CachedRepo.find" {
		t.Errorf("dispatch_inferred = %+v, want CachedRepo.find", resp.DispatchInferred)
	}
}

// A call the index only guesses to reach the parent's method is hidden like any
// other weak caller, and the answer says so.
func TestGraphHidesAWeakCallerOfTheParentClass(t *testing.T) {
	adapter, db := openTestAdapter(t)
	for _, q := range []string{
		`INSERT INTO sense_files (id, path, language, hash, symbols, indexed_at) VALUES (1, 'jobs.rb', 'ruby', 'a', 0, '2026-01-01T00:00:00Z')`,
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end) VALUES (10, 1, 'Base', 'Base', 'class', 1, 3), (20, 1, 'Mail', 'Mail', 'class', 5, 8), (40, 1, 'poll', 'poll', 'function', 9, 9)`,
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end, parent_id) VALUES (11, 1, 'execute', 'Base#execute', 'method', 2, 2, 10), (21, 1, 'execute', 'Mail#execute', 'method', 6, 6, 20)`,
		`INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence) VALUES (20, 10, 'inherits', 1, 1.0), (40, 11, 'calls', 1, 0.3)`,
	} {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	h := makeHandlers(adapter, db)
	for minConfidence, want := range map[float64]int{0.5: 0, 0.3: 1} {
		match := cli.Match{ID: 21}
		resp, _, err := h.buildGraphResponse(context.Background(), match, graphParams{direction: model.DirectionCallers, depth: 1, minConfidence: minConfidence})
		if err != nil {
			t.Fatal(err)
		}
		if want == 1 && resp.DispatchInferred[0].Confidence > 0.25 {
			t.Errorf("a guess at 0.3 is shown at %v", resp.DispatchInferred[0].Confidence)
		}
		if len(resp.DispatchInferred) != want || resp.LowConfidenceHidden != 1-want || (resp.Completeness.Verdict == "partial") != (want == 0) {
			t.Errorf("at %g: %d callers, %d hidden, %q", minConfidence, len(resp.DispatchInferred), resp.LowConfidenceHidden, resp.Completeness.Verdict)
		}
	}
}

// poll is a guess on the parent class and certain on the grandparent: shown for
// the one, it is not also counted as hidden for the other.
func TestGraphDoesNotCountAShownCallerAsHidden(t *testing.T) {
	adapter, db := openTestAdapter(t)
	for _, q := range []string{
		`INSERT INTO sense_files (id, path, language, hash, symbols, indexed_at) VALUES (1, 'jobs.rb', 'ruby', 'a', 0, '2026-01-01T00:00:00Z')`,
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end) VALUES (10, 1, 'Job', 'Job', 'class', 1, 3), (20, 1, 'Base', 'Base', 'class', 5, 8), (30, 1, 'Mail', 'Mail', 'class', 9, 12), (40, 1, 'poll', 'poll', 'function', 13, 13)`,
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end, parent_id) VALUES (11, 1, 'execute', 'Job#execute', 'method', 2, 2, 10), (21, 1, 'execute', 'Base#execute', 'method', 6, 6, 20), (31, 1, 'execute', 'Mail#execute', 'method', 10, 10, 30)`,
		`INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence) VALUES (30, 20, 'inherits', 1, 1.0), (20, 10, 'inherits', 1, 1.0), (40, 21, 'calls', 1, 0.3), (40, 11, 'calls', 1, 1.0)`,
	} {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	resp, _, err := makeHandlers(adapter, db).buildGraphResponse(context.Background(), cli.Match{ID: 31}, graphParams{direction: model.DirectionCallers, depth: 1, minConfidence: 0.5})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.DispatchInferred) != 1 || resp.LowConfidenceHidden != 0 {
		t.Errorf("dispatch_inferred %+v, %d hidden; want poll and none", resp.DispatchInferred, resp.LowConfidenceHidden)
	}
}

// A failed lookup leaves the rest of the answer standing.
func TestDispatchCallersOnAFailedLookup(t *testing.T) {
	adapter, db := openTestAdapter(t)
	h := makeHandlers(adapter, db)
	_ = db.Close()
	root := &model.SymbolContext{Symbol: model.Symbol{ID: 21, Name: "M", Kind: model.KindMethod}}
	if got := h.resolveDispatchCallers(context.Background(), root, &mcpio.GraphResponse{}, 0.5, fileLookup(nil)); got != nil {
		t.Errorf("got %+v, want none", got)
	}
}

// Being called by name three times says nothing about the parent's callers.
func TestGraphShowsParentClassCallersBesideDirectOnes(t *testing.T) {
	resp := scannedGraph(t, map[string]string{
		"Updater.java":      "package shop;\npublic abstract class Updater {\n  public void run() { update(); }\n  protected void update() { }\n}\n",
		"AssetUpdater.java": "package shop;\npublic class AssetUpdater extends Updater {\n  protected void update() { }\n}\n",
		"Admin.java":        "package shop;\npublic class Admin {\n  private AssetUpdater assets;\n  void one() { assets.update(); }\n  void two() { assets.update(); }\n  void three() { assets.update(); }\n}\n",
	}, map[string]any{"symbol": "AssetUpdater.update", "direction": "callers"})
	if len(resp.Edges.CalledBy) != 3 || len(resp.DispatchInferred) != 1 {
		t.Errorf("called_by %d, dispatch_inferred %+v; want 3 and Updater.run", len(resp.Edges.CalledBy), resp.DispatchInferred)
	}
}

func TestGraphListsACallerOfInterfaceAndParentOnce(t *testing.T) {
	resp := scannedGraph(t, map[string]string{
		"Repo.java":     "package shop;\npublic interface Repo { void find(); }\n",
		"BaseRepo.java": "package shop;\npublic class BaseRepo {\n  public void find() { }\n}\n",
		"DiskRepo.java": "package shop;\npublic class DiskRepo extends BaseRepo implements Repo {\n  public void find() { }\n}\n",
		"Shop.java":     "package shop;\npublic class Shop {\n  private Repo repo;\n  private BaseRepo base;\n  void open() { repo.find(); base.find(); }\n}\n",
	}, map[string]any{"symbol": "DiskRepo.find", "direction": "callers"})
	if len(resp.DispatchInferred) != 1 {
		t.Errorf("dispatch_inferred = %+v, want Shop.open once", resp.DispatchInferred)
	}
}

func TestGraphSaysWhenParentClassCallersAreCut(t *testing.T) {
	var calls strings.Builder
	for i := range maxDispatchInferred + 5 {
		fmt.Fprintf(&calls, "  void go%d() { updater.update(); }\n", i)
	}
	resp := scannedGraph(t, map[string]string{
		"Updater.java":      "package shop;\npublic class Updater {\n  public void update() { }\n}\n",
		"AssetUpdater.java": "package shop;\npublic class AssetUpdater extends Updater {\n  public void update() { }\n}\n",
		"Admin.java":        "package shop;\npublic class Admin {\n  private Updater updater;\n" + calls.String() + "}\n",
	}, map[string]any{"symbol": "AssetUpdater.update", "direction": "callers"})
	if len(resp.DispatchInferred) != maxDispatchInferred || resp.OmittedEdges != 5 || resp.Completeness.Verdict != "partial" {
		t.Errorf("%d shown, %d omitted, %q; want %d, 5, partial", len(resp.DispatchInferred), resp.OmittedEdges, resp.Completeness.Verdict, maxDispatchInferred)
	}
}
