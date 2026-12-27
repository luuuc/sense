package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/cli"
	"github.com/luuuc/sense/internal/mcpio"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

// layered is a write behind two interfaces and a parent class: each step up is
// a call that names only the type above. Sync.push is the way in.
func layered() map[string]string {
	return map[string]string{
		"src/main/java/Store.java":     "package shop;\npublic interface Store { void save(); }\n",
		"src/main/java/DiskStore.java": "package shop;\npublic class DiskStore implements Store {\n  public void save() { }\n}\n",
		"src/main/java/Saver.java":     "package shop;\npublic interface Saver { void put(); }\n",
		"src/main/java/MainSaver.java": "package shop;\npublic class MainSaver implements Saver {\n  private Store store;\n  public void put() { store.save(); }\n}\n",
		"src/main/java/Job.java":       "package shop;\npublic abstract class Job {\n  public void run() { step(); }\n  protected void step() { }\n}\n",
		"src/main/java/SaveJob.java":   "package shop;\npublic class SaveJob extends Job {\n  private Saver saver;\n  protected void step() { saver.put(); }\n}\n",
	}
}

func layerCallers(resp mcpio.GraphResponse, depth int) []string {
	var out []string
	for _, l := range resp.Layers {
		if l.Depth != depth {
			continue
		}
		for _, c := range l.Edges.CalledBy {
			out = append(out, c.Symbol)
		}
	}
	slices.Sort(out)
	return out
}

func TestGraphCrossesInterfacesAndParentClassesAtEveryStep(t *testing.T) {
	resp := scannedGraph(t, layered(), map[string]any{"symbol": "DiskStore.save", "direction": "callers", "depth": 3})
	if len(resp.DispatchInferred) != 1 || resp.DispatchInferred[0].Symbol != "MainSaver.put" {
		t.Fatalf("step 1 = %+v, want MainSaver.put", resp.DispatchInferred)
	}
	if got := layerCallers(resp, 2); !slices.Equal(got, []string{"SaveJob.step"}) {
		t.Errorf("step 2 = %v, want SaveJob.step", got)
	}
	if got := layerCallers(resp, 3); !slices.Equal(got, []string{"Job.run"}) {
		t.Errorf("step 3 = %v, want Job.run", got)
	}
	for _, l := range resp.Layers {
		if c := l.Edges.CalledBy[0]; float64(c.Confidence) != DispatchInferredConfidence || c.Ref == "" {
			t.Errorf("step %d caller %+v, want confidence 0.8 and a ref", l.Depth, c)
		}
	}
}

// "Complete" holds up to the last step asked for. The answer says so when the
// walk got that far, and not when it ran out of callers before.
func TestGraphSaysWhereTheWalkEnded(t *testing.T) {
	for depth, want := range map[int]bool{1: false, 2: true, 3: true} {
		resp := scannedGraph(t, layered(), map[string]any{"symbol": "DiskStore.save", "direction": "callers", "depth": depth})
		if got := strings.Contains(resp.Completeness.Advice, fmt.Sprintf("Followed %d steps", depth)); got != want {
			t.Errorf("depth %d: %q", depth, resp.Completeness.Advice)
		}
	}
	resp := scannedGraph(t, layered(), map[string]any{"symbol": "MainSaver.put", "direction": "callers", "depth": 3})
	if strings.Contains(resp.Completeness.Advice, "Followed") {
		t.Errorf("the walk ended by itself, yet: %q", resp.Completeness.Advice)
	}
}

func TestGraphOnCalleesDoesNotCross(t *testing.T) {
	resp := scannedGraph(t, layered(), map[string]any{"symbol": "SaveJob.step", "direction": "callees", "depth": 3})
	if len(resp.DispatchInferred) != 0 || layerCallers(resp, 2) != nil {
		t.Errorf("callees answer lists callers: %+v %+v", resp.DispatchInferred, resp.Layers)
	}
}

// UserJob.sync runs the step its own class inherits, never SaveJob's.
func TestGraphLeavesOutInheritedCallsInLaterSteps(t *testing.T) {
	files := layered()
	files["src/main/java/UserJob.java"] = "package shop;\npublic class UserJob extends Job {\n  public void sync() { step(); }\n}\n"
	resp := scannedGraph(t, files, map[string]any{"symbol": "DiskStore.save", "direction": "callers", "depth": 3})
	if got := layerCallers(resp, 3); !slices.Equal(got, []string{"Job.run"}) {
		t.Errorf("step 3 = %v, want Job.run alone", got)
	}
}

// A fake in a test folder is called through the interface by production code
// that never runs it.
func TestGraphDoesNotCrossFromATestFake(t *testing.T) {
	resp := scannedGraph(t, map[string]string{
		"src/main/java/Clock.java":     "package shop;\npublic class Clock {\n  public void tick() { }\n}\n",
		"src/main/java/Store.java":     "package shop;\npublic interface Store { void save(); }\n",
		"src/main/java/Shop.java":      "package shop;\npublic class Shop {\n  private Store store;\n  void sell() { store.save(); }\n}\n",
		"src/test/java/FakeStore.java": "package shop;\npublic class FakeStore implements Store {\n  private Clock clock;\n  public void save() { clock.tick(); }\n}\n",
	}, map[string]any{"symbol": "Clock.tick", "direction": "callers", "depth": 2})
	if got := layerCallers(resp, 2); got != nil {
		t.Errorf("step 2 = %v, want none", got)
	}
}

// Every entity has getId and all the code calls it: a caller says next to
// nothing about which one runs, so the walk stops there and says so.
func TestGraphStopsAtAWideInterfaceAndSaysSo(t *testing.T) {
	files := map[string]string{
		"src/main/java/Clock.java": "package shop;\npublic class Clock {\n  public void tick() { }\n}\n",
		"src/main/java/HasId.java": "package shop;\npublic interface HasId { void getId(); }\n",
	}
	for i := range 12 {
		body := ""
		if i == 0 {
			body = "clock.tick();"
		}
		files[fmt.Sprintf("src/main/java/E%d.java", i)] = fmt.Sprintf("package shop;\npublic class E%d implements HasId {\n  private Clock clock;\n  public void getId() { %s }\n}\n", i, body)
		files[fmt.Sprintf("src/main/java/U%d.java", i)] = fmt.Sprintf("package shop;\npublic class U%d {\n  private HasId it;\n  void use() { it.getId(); }\n}\n", i)
	}
	files["src/main/java/Bell.java"] = "package shop;\npublic class Bell {\n  private Clock clock;\n  void a() { clock.tick(); }\n  void b() { clock.tick(); }\n}\n"
	args := map[string]any{"symbol": "Clock.tick", "direction": "callers", "depth": 2}
	h := scannedHandlers(t, files)
	h.defaults.GraphTokenBudget = 1
	if cut, err := h.handleGraph(context.Background(), toolReq(args)); err != nil || !strings.Contains(resultText(t, cut), "stop at HasId.getId") || !strings.Contains(resultText(t, cut), "edges dropped") {
		t.Errorf("cut for size, the answer does not say both: %v %s", err, resultText(t, cut))
	}
	resp := scannedGraph(t, files, args)
	if got := layerCallers(resp, 2); got != nil {
		t.Errorf("step 2 = %v, want none", got)
	}
	if resp.Completeness.Verdict != "partial" || !strings.Contains(resp.Completeness.Advice, "HasId.getId") {
		t.Errorf("%+v, want partial and HasId.getId named", resp.Completeness)
	}
}

func TestGraphAskedForTooManyStepsAnswersThree(t *testing.T) {
	h := scannedHandlers(t, layered())
	result, err := h.handleGraph(context.Background(), toolReq(map[string]any{"symbol": "DiskStore.save", "direction": "callers", "depth": 5}))
	if err != nil || result.IsError {
		t.Fatalf("handleGraph: %v %s", err, resultText(t, result))
	}
	var resp mcpio.GraphResponse
	if err := json.Unmarshal([]byte(resultText(t, result)), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Layers) != 2 || resp.Completeness.Verdict != "partial" || !strings.Contains(resp.Completeness.Advice, "Depth 5 was asked, 3 is the most") {
		t.Errorf("%d layers, %+v; want three steps and a word about depth 5", len(resp.Layers), resp.Completeness)
	}
}

// Shop.sell surely calls the interface, Lead.guess only seems to. What a guess
// leads to is a guess on a guess: the walk goes on from sell alone.
func TestGraphDoesNotWalkOnFromAGuess(t *testing.T) {
	adapter, db := openTestAdapter(t)
	for _, q := range []string{
		`INSERT INTO sense_files (id, path, language, hash, symbols, indexed_at) VALUES (1, 'shop.rb', 'ruby', 'a', 0, '2026-01-01T00:00:00Z')`,
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end) VALUES (10, 1, 'Store', 'Store', 'interface', 1, 1), (20, 1, 'Disk', 'Disk', 'class', 2, 2), (30, 1, 'Seller', 'Seller', 'interface', 3, 3), (40, 1, 'Shop', 'Shop', 'class', 4, 4), (50, 1, 'Lead', 'Lead', 'class', 5, 5), (60, 1, 'Guesser', 'Guesser', 'interface', 6, 6), (80, 1, 'Relay', 'Relay', 'class', 6, 6), (90, 1, 'Relayer', 'Relayer', 'interface', 6, 6), (76, 1, 'echo', 'echo', 'function', 9, 9), (71, 1, 'till', 'till', 'function', 7, 7), (72, 1, 'weak', 'weak', 'function', 8, 8), (73, 1, 'far', 'far', 'function', 9, 9), (74, 1, 'names', 'names', 'function', 9, 9), (75, 1, 'beyond', 'beyond', 'function', 9, 9)`,
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end, parent_id) VALUES (11, 1, 'save', 'Store.save', 'method', 1, 1, 10), (21, 1, 'save', 'Disk.save', 'method', 2, 2, 20), (31, 1, 'sell', 'Seller.sell', 'method', 3, 3, 30), (41, 1, 'sell', 'Shop.sell', 'method', 4, 4, 40), (51, 1, 'guess', 'Lead.guess', 'method', 5, 5, 50), (61, 1, 'guess', 'Guesser.guess', 'method', 6, 6, 60), (81, 1, 'pass', 'Relay.pass', 'method', 6, 6, 80), (91, 1, 'pass', 'Relayer.pass', 'method', 6, 6, 90)`,
		`INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence) VALUES (20, 10, 'inherits', 1, 1), (40, 30, 'inherits', 1, 1), (50, 60, 'inherits', 1, 1), (80, 90, 'inherits', 1, 1),
			(41, 11, 'calls', 1, 1), (51, 11, 'calls', 1, 0.3), (71, 31, 'calls', 1, 1), (72, 31, 'calls', 1, 0.5), (74, 31, 'references', 1, 1), (73, 51, 'calls', 1, 1), (75, 61, 'calls', 1, 1), (81, 41, 'calls', 1, 0.3), (76, 91, 'calls', 1, 1)`,
	} {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	ask := func(id int64) mcpio.GraphResponse {
		t.Helper()
		resp, _, err := makeHandlers(adapter, db).buildGraphResponse(context.Background(), cli.Match{ID: id}, graphParams{direction: model.DirectionCallers, depth: 3, minConfidence: 0.05})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	resp := ask(21)
	if len(resp.DispatchInferred) != 2 {
		t.Errorf("step 1 = %+v, want sell and the guess", resp.DispatchInferred)
	}
	if got := layerCallers(resp, 2); !slices.Equal(got, []string{"Relay.pass", "till"}) {
		t.Errorf("step 2 = %v, want till and the guessed pass", got)
	}
	if got := layerCallers(resp, 3); got != nil {
		t.Errorf("step 3 = %v, want nothing inferred from pass", got)
	}
	// Asked about the interface itself, the guess is a direct caller: its own
	// callers show, as before, but nothing is inferred from it.
	if got := layerCallers(ask(11), 2); !slices.Equal(got, []string{"Relay.pass", "far", "till"}) {
		t.Errorf("step 2 of the interface = %v, want pass, far and till", got)
	}
}

// Shop.open reaches DiskRepo.find and CloudRepo.find through Repo.find. When a
// read on the way fails, the answer is an error and not a shorter list.
func TestGraphReportsAFailedStep(t *testing.T) {
	files := map[string]string{
		"Repo.java":      "package shop;\npublic interface Repo { void find(); }\n",
		"DiskRepo.java":  "package shop;\npublic class DiskRepo implements Repo {\n  public void find() { Disk.read(); }\n}\n",
		"CloudRepo.java": "package shop;\npublic class CloudRepo implements Repo {\n  public void find() { Disk.read(); }\n}\n",
		"Disk.java":      "package shop;\npublic class Disk {\n  public static void read() { }\n}\n",
		"Shop.java":      "package shop;\npublic class Shop {\n  private Repo repo;\n  void open() { repo.find(); }\n}\n",
	}
	ctx := context.Background()
	reached := func(h *handlers) ([]model.EdgeRef, error) {
		ids, err := sqlite.Column[int64](ctx, h.db, `SELECT id FROM sense_symbols WHERE qualified IN ('DiskRepo.find', 'CloudRepo.find')`)
		if err != nil || len(ids) != 2 {
			t.Fatalf("ids %v, err %v", ids, err)
		}
		return (&callersThrough{h: h}).find(ctx, ids)
	}
	damage := func(h *handlers, stmt string) {
		if _, err := h.db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	h := scannedHandlers(t, files)
	if refs, err := reached(h); err != nil || len(refs) != 1 {
		t.Fatalf("refs %+v, err %v; want Shop.open once", refs, err)
	}
	damage(h, `UPDATE sense_edges SET line = 'x' WHERE target_id = (SELECT id FROM sense_symbols WHERE qualified = 'Repo.find')`)
	if _, err := reached(h); err == nil {
		t.Error("an interface method that cannot be read was left out silently")
	}
	if _, err := h.handleGraph(ctx, toolReq(map[string]any{"symbol": "Disk.read", "direction": "callers"})); err == nil {
		t.Error("sense_graph answered without the step it could not read")
	}
	damage(h, `DROP TABLE sense_call_types`)
	if _, err := reached(h); err == nil {
		t.Error("a failed lookup of the inherited calls was swallowed")
	}
	_ = h.db.Close()
	if _, err := (&callersThrough{h: h}).find(ctx, []int64{1}); err == nil {
		t.Error("a failed lookup of the interfaces was swallowed")
	}
	if _, err := h.resolveSymbol(ctx, "sense_graph", "Disk.read", "Disk.java"); err == nil {
		t.Error("a failed lookup of the name was swallowed")
	}
}
