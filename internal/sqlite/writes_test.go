package sqlite_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

func TestPreparedStatements(t *testing.T) {
	a := openTestDB(t)
	ctx := context.Background()

	fid := seedFile(t, a, "prep.go", "go", "h1")

	// Test PrepareSymbolStmt + ExecSymbolStmt
	symStmt, err := a.PrepareSymbolStmt(ctx)
	if err != nil {
		t.Fatalf("PrepareSymbolStmt: %v", err)
	}
	defer func() { _ = symStmt.Close() }()

	sid, err := sqlite.ExecSymbolStmt(ctx, symStmt, &model.Symbol{
		FileID: fid, Name: "F", Qualified: "pkg.F",
		Kind: "function", LineStart: 1, LineEnd: 5,
	})
	if err != nil {
		t.Fatalf("ExecSymbolStmt: %v", err)
	}
	if sid == 0 {
		t.Error("ExecSymbolStmt returned 0 id")
	}

	sid2, err := sqlite.ExecSymbolStmt(ctx, symStmt, &model.Symbol{
		FileID: fid, Name: "G", Qualified: "pkg.G",
		Kind: "function", LineStart: 10, LineEnd: 15,
	})
	if err != nil {
		t.Fatalf("ExecSymbolStmt second: %v", err)
	}
	if sid2 == 0 || sid2 == sid {
		t.Error("second symbol should have different non-zero id")
	}

	// Test PrepareEdgeStmt + ExecEdgeStmt
	edgeStmt, err := a.PrepareEdgeStmt(ctx)
	if err != nil {
		t.Fatalf("PrepareEdgeStmt: %v", err)
	}
	defer func() { _ = edgeStmt.Close() }()

	err = sqlite.ExecEdgeStmt(ctx, edgeStmt, &model.Edge{
		SourceID: &sid, TargetID: sid2, Kind: model.EdgeCalls,
		FileID: fid, Confidence: 1.0,
	})
	if err != nil {
		t.Fatalf("ExecEdgeStmt: %v", err)
	}
	var written int
	if err := a.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sense_edges WHERE source_id = ? AND target_id = ?`, sid, sid2).Scan(&written); err != nil || written != 1 {
		t.Errorf("edges written = %d, %v, want 1", written, err)
	}

	// Test PrepareEmbeddingStmt
	embedStmt, err := a.PrepareEmbeddingStmt(ctx)
	if err != nil {
		t.Fatalf("PrepareEmbeddingStmt: %v", err)
	}
	defer func() { _ = embedStmt.Close() }()

	_, err = embedStmt.ExecContext(ctx, sid, []byte{4, 5, 6})
	if err != nil {
		t.Fatalf("PrepareEmbeddingStmt exec: %v", err)
	}
}

func TestDeleteMeta(t *testing.T) {
	a := openTestDB(t)
	ctx := context.Background()

	if err := a.WriteMeta(ctx, "test_key", "test_value"); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}

	val, err := a.ReadMeta(ctx, "test_key")
	if err != nil {
		t.Fatalf("ReadMeta: %v", err)
	}
	if val != "test_value" {
		t.Errorf("ReadMeta = %q, want test_value", val)
	}

	if err := a.DeleteMeta(ctx, "test_key"); err != nil {
		t.Fatalf("DeleteMeta: %v", err)
	}

	val, err = a.ReadMeta(ctx, "test_key")
	if err != nil {
		t.Fatalf("ReadMeta after delete: %v", err)
	}
	if val != "" {
		t.Errorf("ReadMeta after delete = %q, want empty", val)
	}

	// Delete non-existent key should not error
	if err := a.DeleteMeta(ctx, "nonexistent"); err != nil {
		t.Fatalf("DeleteMeta nonexistent: %v", err)
	}
}

func TestEdgeWithNilLine(t *testing.T) {
	a := openTestDB(t)
	ctx := context.Background()

	fid := seedFile(t, a, "edge.go", "go", "h1")
	s1 := seedSymbol(t, a, fid, "A", "pkg.A", "class")
	s2 := seedSymbol(t, a, fid, "B", "pkg.B", "class")

	// Edge without line information
	eid, err := a.WriteEdge(ctx, &model.Edge{
		SourceID: &s1, TargetID: s2, Kind: model.EdgeCalls,
		FileID: fid, Line: nil, Confidence: 0.8,
	})
	if err != nil {
		t.Fatalf("WriteEdge nil line: %v", err)
	}
	if eid == 0 {
		t.Error("WriteEdge returned 0 id")
	}

	edges, err := a.EdgesOfKind(ctx, model.EdgeCalls)
	if err != nil {
		t.Fatalf("EdgesOfKind: %v", err)
	}
	if len(edges) != 1 {
		t.Fatalf("EdgesOfKind len = %d, want 1", len(edges))
	}
	if edges[0].Line != nil {
		t.Error("edge line should be nil")
	}
}

func TestEdgeWithNilSourceID(t *testing.T) {
	a := openTestDB(t)
	ctx := context.Background()

	fid := seedFile(t, a, "edge.go", "go", "h1")
	s2 := seedSymbol(t, a, fid, "B", "pkg.B", "class")

	// Edge with nil source (unresolved edge)
	eid, err := a.WriteEdge(ctx, &model.Edge{
		SourceID: nil, TargetID: s2, Kind: model.EdgeCalls,
		FileID: fid, Confidence: 0.5,
	})
	if err != nil {
		t.Fatalf("WriteEdge nil source: %v", err)
	}
	if eid == 0 {
		t.Error("WriteEdge returned 0 id")
	}
}

func TestDeleteFile(t *testing.T) {
	a := openTestDB(t)
	ctx := context.Background()

	seedFile(t, a, "remove.go", "go", "h1")
	seedFile(t, a, "keep.go", "go", "h2")

	if err := a.DeleteFile(ctx, "remove.go"); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}

	paths, err := a.FilePaths(ctx)
	if err != nil {
		t.Fatalf("FilePaths: %v", err)
	}
	if len(paths) != 1 || paths[0] != "keep.go" {
		t.Errorf("FilePaths after delete = %v, want [keep.go]", paths)
	}

	// Delete non-existent path should not error
	if err := a.DeleteFile(ctx, "nonexistent.go"); err != nil {
		t.Fatalf("DeleteFile nonexistent: %v", err)
	}
}

func TestStampFilesStampsEveryIDAcrossChunks(t *testing.T) {
	a := openTestDB(t)
	ctx := context.Background()

	// More files than one UPDATE chunk holds, so the loop runs twice.
	ids := make([]int64, 0, 501)
	for i := range 501 {
		ids = append(ids, seedFile(t, a, fmt.Sprintf("f%d.go", i), "go", "h"))
	}
	other := seedFile(t, a, "untouched.go", "go", "h")

	at := time.Date(2030, 1, 2, 3, 4, 5, 6, time.UTC)
	if err := a.StampFiles(ctx, ids, at); err != nil {
		t.Fatalf("StampFiles: %v", err)
	}

	want := at.Format(time.RFC3339Nano)
	var n int
	if err := a.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sense_files WHERE indexed_at = ?`, want).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != len(ids) {
		t.Errorf("stamped rows = %d, want %d", n, len(ids))
	}
	var got string
	if err := a.DB().QueryRowContext(ctx,
		`SELECT indexed_at FROM sense_files WHERE id = ?`, other).Scan(&got); err != nil {
		t.Fatalf("read untouched: %v", err)
	}
	if got == want {
		t.Error("a file not in ids was restamped")
	}
}

func TestStampFilesNoIDsIsNoop(t *testing.T) {
	if err := openTestDB(t).StampFiles(context.Background(), nil, time.Now()); err != nil {
		t.Fatalf("StampFiles(nil): %v", err)
	}
}

func TestStampFilesClosedAdapterErrors(t *testing.T) {
	if err := closedAdapter(t).StampFiles(context.Background(), []int64{1}, time.Now()); err == nil {
		t.Fatal("StampFiles on a closed adapter must error")
	}
}
