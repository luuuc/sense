package scan

import (
	"context"
	"database/sql"
	"io"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/ignore"
	"github.com/luuuc/sense/internal/model"
)

// cancelOnPrepareStore cancels the pass's context once the edge statement is
// prepared, so the first edge written after it fails.
type cancelOnPrepareStore struct {
	indexStore
	cancel context.CancelFunc
}

func (c *cancelOnPrepareStore) PrepareEdgeStmt(ctx context.Context) (*sql.Stmt, error) {
	stmt, err := c.indexStore.PrepareEdgeStmt(ctx)
	c.cancel()
	return stmt, err
}

// A send fans out to every handler's copy of its message. A failed write in
// that fan-out must fail the resolve pass, not leave a send half-linked.
func TestMediatorFanOutSurfacesAWriteFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeSource(t, dir, "Api.cs", "class OrdersController {}\n")
	adapter := openIndex(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fid, err := adapter.WriteFile(ctx, &model.File{Path: "Api.cs", Language: "csharp"})
	if err != nil {
		t.Fatal(err)
	}
	src, err := adapter.WriteSymbol(ctx, &model.Symbol{FileID: fid, Name: "Post", Qualified: "Shop.Api.OrdersController.Post", Kind: model.KindMethod, LineStart: 1, LineEnd: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.WriteSymbol(ctx, &model.Symbol{FileID: fid, Name: "PlaceOrder", Qualified: "mediator:Shop.PlaceOrder", Kind: model.KindClass, LineStart: 1, LineEnd: 1}); err != nil {
		t.Fatal(err)
	}
	h := &harness{
		ctx:            ctx,
		idx:            &cancelOnPrepareStore{indexStore: adapter, cancel: cancel},
		out:            io.Discard,
		warn:           io.Discard,
		root:           dir,
		matcher:        ignore.New(ignore.DefaultPatterns()...),
		defaultMatcher: ignore.New(ignore.DefaultPatterns()...),
		collector:      newWarningCollector(),
		progress:       &progress{},
		seenPaths:      map[string]bool{},
	}
	h.pendingEdges = []pendingEdge{
		{SourceID: src, SourceQualified: "Shop.Api.OrdersController.Post", TargetName: "mediator:Shop.PlaceOrder", Kind: model.EdgeCalls, FileID: fid, Confidence: 1.0},
	}
	err = h.resolveAndWriteEdges()
	if err == nil || !strings.Contains(err.Error(), "target=mediator:Shop.PlaceOrder") {
		t.Fatalf("a failed mediator edge write must fail the resolve pass, got %v", err)
	}
}
