package mcpserver

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/luuuc/sense/internal/mcpio"
	"github.com/luuuc/sense/internal/metrics"
	"github.com/luuuc/sense/internal/profile"
	"github.com/luuuc/sense/internal/search"
)

// A caller that reaches the queried method only through its interface usually
// lives in a file the graph's own edges never touched (the handler calling a
// repository trait). It must still carry its file and path:line ref, or the
// agent is handed a name it cannot cite.
func TestDispatchCallerInAnUnloadedFileKeepsItsRef(t *testing.T) {
	adapter, db := openTestAdapter(t)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO sense_files (id, path, language, hash, symbols, indexed_at) VALUES (1, 'repo.rs', 'rust', 'a', 0, '2026-01-01T00:00:00Z')`,
		`INSERT INTO sense_files (id, path, language, hash, symbols, indexed_at) VALUES (3, 'handlers.rs', 'rust', 'b', 0, '2026-01-01T00:00:00Z')`,
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end) VALUES (10, 1, 'OrderRepo', 'OrderRepo', 'interface', 1, 3)`,
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end, parent_id) VALUES (11, 1, 'insert', 'OrderRepo::insert', 'method', 2, 2, 10)`,
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end) VALUES (20, 1, 'PgOrderRepo', 'PgOrderRepo', 'class', 5, 5)`,
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end, parent_id) VALUES (21, 1, 'insert', 'PgOrderRepo::insert', 'method', 8, 8, 20)`,
		`INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence) VALUES (20, 10, 'inherits', 1, 1.0)`,
		`INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end) VALUES (40, 3, 'create_order', 'create_order', 'function', 4, 9)`,
		`INSERT INTO sense_edges (source_id, target_id, kind, file_id, line, confidence) VALUES (40, 11, 'calls', 3, 5, 0.9)`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	tracker := metrics.NewTracker(adapter.DB())
	defer tracker.Close()
	h := &handlers{
		adapter: adapter, db: db, dir: t.TempDir(),
		search: search.NewEngine(adapter, nil, nil), tracker: tracker,
		defaults: profile.DefaultParams(), seenSymbols: map[int64]bool{},
	}

	result, err := h.handleGraph(ctx, toolReq(map[string]any{"symbol": "PgOrderRepo::insert"}))
	if err != nil || result.IsError {
		t.Fatalf("handleGraph: %v %s", err, resultText(t, result))
	}
	var resp mcpio.GraphResponse
	if err := json.Unmarshal([]byte(resultText(t, result)), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.DispatchInferred) != 1 {
		t.Fatalf("dispatch_inferred = %+v, want create_order", resp.DispatchInferred)
	}
	got := resp.DispatchInferred[0]
	if got.File == nil || *got.File != "handlers.rs" || got.Ref != "handlers.rs:4" {
		t.Errorf("create_order file=%v ref=%q, want handlers.rs and handlers.rs:4", got.File, got.Ref)
	}
}
