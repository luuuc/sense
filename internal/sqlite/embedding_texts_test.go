package sqlite_test

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

// A module's text lists who includes it, so a new includer outdates the module,
// though its file stays as it was.
func TestOutsideLinksOutdateAnUntouchedFile(t *testing.T) {
	ctx := context.Background()
	a := openTestDB(t)
	notes, order := seedFile(t, a, "notes.rb", "ruby", "h"), seedFile(t, a, "order.rb", "ruby", "h")
	module := seedSymbol(t, a, notes, "Notes", "Notes", "module")
	class := seedSymbol(t, a, order, "Order", "Order", "class")
	user := seedSymbol(t, a, order, "User", "User", "class")

	record := func() {
		t.Helper()
		links, err := a.OutsideLinks(ctx)
		if err != nil {
			t.Fatal(err)
		}
		stmt, err := a.PrepareEmbeddingTextStmt(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = stmt.Close() }()
		for _, id := range []int64{module, class} { // User has no record
			if _, err := stmt.Exec(id, "text", links[id]); err != nil {
				t.Fatal(err)
			}
			if err := a.WriteEmbedding(ctx, id, []byte{0}); err != nil {
				t.Fatal(err)
			}
		}
	}
	files := func(want ...int64) {
		t.Helper()
		if got, err := a.FilesWithNewOutsideLinks(ctx); err != nil || !slices.Equal(got, want) {
			t.Errorf("files = %v, %v, want %v", got, err, want)
		}
	}
	record()
	files()

	line := 2
	for _, source := range []int64{class, user} {
		if _, err := a.WriteEdge(ctx, &model.Edge{SourceID: &source, TargetID: module, Kind: model.EdgeIncludes, FileID: order, Line: &line, Confidence: 1}); err != nil {
			t.Fatal(err)
		}
	}
	files(notes)
	record()
	files()

	if _, err := a.DB().Exec(`DELETE FROM sense_edges`); err != nil {
		t.Fatal(err)
	}
	files(notes)

	if err := a.WriteEmbedding(ctx, user, []byte{0}); err != nil {
		t.Fatal(err)
	}
	texts, err := a.EmbeddedTexts(ctx, []int64{notes, order})
	if want := map[int64]string{module: "text", class: "text", user: ""}; err != nil || !reflect.DeepEqual(texts, want) {
		t.Errorf("EmbeddedTexts = %v, %v, want %v", texts, err, want)
	}
	if err := a.DeleteEmbeddings(ctx, []int64{module, user}); err != nil {
		t.Fatal(err)
	}
	if n, err := a.EmbeddingDebtCount(ctx); err != nil || n != 2 {
		t.Errorf("pending = %d, %v, want 2", n, err)
	}
}

func TestEmbeddingTextErrorsOnClosedDB(t *testing.T) {
	ctx := context.Background()
	a := closedAdapter(t)
	for name, call := range map[string]func() error{
		"EmbeddedTexts":            func() error { _, err := a.EmbeddedTexts(ctx, []int64{1}); return err },
		"DeleteEmbeddings":         func() error { return a.DeleteEmbeddings(ctx, []int64{1}) },
		"OutsideLinks":             func() error { _, err := a.OutsideLinks(ctx); return err },
		"FilesWithNewOutsideLinks": func() error { _, err := a.FilesWithNewOutsideLinks(ctx); return err },
	} {
		if call() == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// A record that cannot be read is an error, never "nothing is outdated".
func TestFilesWithNewOutsideLinksReportsUnreadableRecords(t *testing.T) {
	for name, damage := range map[string]string{
		"damaged value": `PRAGMA foreign_keys = OFF; INSERT INTO sense_embedding_texts (symbol_id, hash, outside) VALUES (1, 'h', 'damaged')`,
		"missing table": `DROP TABLE sense_embedding_texts`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			a, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = a.Close() }()
			if _, err := a.DB().Exec(damage); err != nil {
				t.Fatal(err)
			}
			if _, err := a.FilesWithNewOutsideLinks(ctx); err == nil {
				t.Error("expected an error")
			}
		})
	}
}
