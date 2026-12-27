package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/mcpio"
	"github.com/luuuc/sense/internal/model"
)

// shop is a service that tests call directly and the application calls through
// its interface.
func shop(testCalls, appCalls int) map[string]string {
	calls := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "  void go%d() { orders.place(); }\n", i)
		}
		return b.String()
	}
	return map[string]string{
		"src/main/java/shop/Orders.java":            "package shop;\npublic interface Orders { void place(); }\n",
		"src/main/java/shop/DefaultOrders.java":     "package shop;\npublic class DefaultOrders implements Orders {\n  public void place() { }\n}\n",
		"src/main/java/shop/Checkout.java":          "package shop;\npublic class Checkout {\n  private Orders orders;\n" + calls(appCalls) + "}\n",
		"src/test/java/shop/DefaultOrdersTest.java": "package shop;\npublic class DefaultOrdersTest {\n  private DefaultOrders orders;\n" + calls(testCalls) + "}\n",
	}
}

// Three tests call the class itself, and the one production caller goes through
// the interface: "complete" without it was read as unused in production.
func TestGraphShowsInterfaceCallersBesideDirectOnes(t *testing.T) {
	resp := scannedGraph(t, shop(3, 1), map[string]any{"symbol": "DefaultOrders.place", "direction": "callers"})
	if len(resp.Edges.CalledBy) != 3 || len(resp.DispatchInferred) != 1 || resp.DispatchInferred[0].Symbol != "Checkout.go0" {
		t.Errorf("called_by %d, dispatch_inferred %+v; want 3 and Checkout.go0", len(resp.Edges.CalledBy), resp.DispatchInferred)
	}
}

// When not every caller fits, the tests go first, and the answer says so.
func TestGraphCutsTestsBeforeProductionCallers(t *testing.T) {
	resp := scannedGraph(t, shop(maxDispatchInferred, 1), map[string]any{"symbol": "Orders.place", "direction": "callers"})
	if len(resp.DispatchInferred) != maxDispatchInferred || resp.Completeness.Verdict != "complete" {
		t.Fatalf("%d shown, %q; want all %d, complete", len(resp.DispatchInferred), resp.Completeness.Verdict, maxDispatchInferred)
	}
	files := shop(maxDispatchInferred+4, 0)
	// Scanned after the tests, and only guessed to be a caller.
	files["zoo/Till.java"] = "package zoo;\npublic class Till {\n  private DefaultOrders orders;\n  void ring() { orders.place(); }\n}\n"
	resp = scannedGraph(t, files, map[string]any{"symbol": "Orders.place", "direction": "callers"})
	if len(resp.DispatchInferred) != maxDispatchInferred || resp.OmittedEdges != 5 || resp.Completeness.Verdict != "partial" {
		t.Errorf("%d shown, %d omitted, %q; want %d, 5, partial", len(resp.DispatchInferred), resp.OmittedEdges, resp.Completeness.Verdict, maxDispatchInferred)
	}
	if got := resp.DispatchInferred[0].Symbol; got != "Till.ring" {
		t.Errorf("first caller = %s, want Till.ring", got)
	}
}

// A call the index only guesses to go through the interface is still shown, as
// the guess it is and after the certain ones.
func TestGraphShowsAGuessedInterfaceCallerAsAGuess(t *testing.T) {
	adapter, db := openTestAdapter(t)
	seedInterfaceFixture(t, db)
	for _, q := range []string{
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end) VALUES (35, 2, 'Sure', 'pkg.Sure', 'function', 20, 25)`,
		`UPDATE sense_edges SET confidence = 0.3 WHERE source_id = 40`,
		`INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence) VALUES (35, 11, 'calls', 2, 1.0), (NULL, 11, 'calls', 2, 1.0)`,
	} {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	root := &model.SymbolContext{Symbol: model.Symbol{ID: 21, Name: "M", Qualified: "pkg.S.M", Kind: model.KindMethod}}
	got := makeHandlers(adapter, db).resolveDispatchCallers(context.Background(), root, &mcpio.GraphResponse{}, mcpio.GraphConfidenceFloor, fileLookup(nil))
	if len(got) != 2 || got[0].Symbol != "pkg.Sure" || got[1].Symbol != "pkg.G" || got[1].Confidence > 0.25 {
		t.Errorf("got %+v, want pkg.Sure, then pkg.G at 0.24", got)
	}
}

// The parent class implements the interface, so its child does too: calling
// through it runs the child's method, as sense_blast already says.
func TestGraphShowsCallersThroughAnInheritedInterface(t *testing.T) {
	resp := scannedGraph(t, map[string]string{
		"Actor.java":     "package shop;\npublic interface Actor { void fail(); }\n",
		"BaseActor.java": "package shop;\npublic abstract class BaseActor implements Actor { }\n",
		"AppActor.java":  "package shop;\npublic class AppActor extends BaseActor {\n  public void fail() { }\n}\n",
		"Mailbox.java":   "package shop;\npublic class Mailbox {\n  private Actor actor;\n  void run() { actor.fail(); }\n}\n",
	}, map[string]any{"symbol": "AppActor.fail", "direction": "callers"})
	if len(resp.DispatchInferred) != 1 || resp.DispatchInferred[0].Symbol != "Mailbox.run" {
		t.Errorf("dispatch_inferred = %+v, want Mailbox.run", resp.DispatchInferred)
	}
}

// Every implementation is looked at, however many there are.
func TestGraphReadsEveryImplementation(t *testing.T) {
	files := map[string]string{"Rule.java": "package shop;\npublic interface Rule { void apply(); }\n"}
	for i := range 30 {
		files[fmt.Sprintf("Rule%d.java", i)] = fmt.Sprintf("package shop;\npublic class Rule%d implements Rule {\n  public void apply() { }\n}\n", i)
		files[fmt.Sprintf("Use%d.java", i)] = fmt.Sprintf("package shop;\npublic class Use%d {\n  private Rule%d rule;\n  void run() { rule.apply(); }\n}\n", i, i)
	}
	resp := scannedGraph(t, files, map[string]any{"symbol": "Rule.apply", "direction": "callers"})
	if len(resp.DispatchInferred) != 30 {
		t.Errorf("%d callers, want 30", len(resp.DispatchInferred))
	}
}

// A caller cut to fit the token budget was never shown, so a later sense_blast
// must still list it.
func TestBlastListsTheInterfaceCallersGraphCut(t *testing.T) {
	h := scannedHandlers(t, shop(0, 40))
	h.defaults.GraphTokenBudget = 900
	res, err := h.handleGraph(context.Background(), toolReq(map[string]any{"symbol": "DefaultOrders.place", "direction": "callers"}))
	if err != nil || res.IsError {
		t.Fatalf("handleGraph: %v %s", err, resultText(t, res))
	}
	var graph struct {
		DispatchInferred []struct{ Symbol string } `json:"dispatch_inferred"`
		Completeness     struct{ Verdict string }
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &graph); err != nil {
		t.Fatal(err)
	}
	shown := len(graph.DispatchInferred)
	if shown == 0 || shown == 40 || graph.Completeness.Verdict != "partial" {
		t.Fatalf("%d of 40 callers shown, %q; want some cut, and partial", shown, graph.Completeness.Verdict)
	}
	if blast := runBlast(t, h, "Orders.place"); blast.SeenElsewhere == nil || blast.SeenElsewhere.Count != shown {
		t.Errorf("seen_elsewhere = %+v, want the %d callers graph showed", blast.SeenElsewhere, shown)
	}
}

// sense_search finds a method by name, which says nothing about whom it calls:
// only a caller that sense_graph or sense_blast returned may be left out.
func TestBlastListsACallerThatSearchFound(t *testing.T) {
	h := scannedHandlers(t, shop(0, 1))
	res, err := h.handleSearch(context.Background(), toolReq(map[string]any{"query": "Checkout.go0"}))
	if err != nil || res.IsError || !strings.Contains(resultText(t, res), "Checkout.go0") {
		t.Fatalf("handleSearch: %v %s", err, resultText(t, res))
	}
	if blast := runBlast(t, h, "Orders.place"); blast.SeenElsewhere != nil || len(blast.DirectCallers) != 1 {
		t.Errorf("direct callers %+v, seen_elsewhere %+v; want Checkout.go0 listed", blast.DirectCallers, blast.SeenElsewhere)
	}
}
