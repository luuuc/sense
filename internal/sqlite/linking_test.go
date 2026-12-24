package sqlite_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

func TestFileHashesAreBlankedAndSetBack(t *testing.T) {
	a := openTestDB(t)
	ctx := context.Background()
	one, two := seedFile(t, a, "one.rb", "ruby", "h1"), seedFile(t, a, "two.rb", "ruby", "h2")

	if err := a.MarkUnlinked(ctx, []int64{one}); err != nil {
		t.Fatal(err)
	}
	files, err := a.FileHashMap(ctx)
	if err != nil || files["one.rb"].Hash != "" || files["two.rb"].Hash != "h2" {
		t.Fatalf("after marking: %v, %v", files, err)
	}
	if err := a.SetFileHashes(ctx, map[int64]string{one: "h3", two: "h4"}); err != nil {
		t.Fatal(err)
	}
	files, err = a.FileHashMap(ctx)
	if err != nil || files["one.rb"].Hash != "h3" || files["two.rb"].Hash != "h4" {
		t.Errorf("after setting: %v, %v", files, err)
	}
}

func TestDeclarationsOfAFile(t *testing.T) {
	a := openTestDB(t)
	ctx := context.Background()
	file := seedFile(t, a, "user.rb", "ruby", "h")
	user := seedSymbol(t, a, file, "User", "User", "class")
	order := seedSymbol(t, a, file, "Order", "Shop::Order", "class")
	line := 2
	for _, e := range []model.Edge{
		{SourceID: &user, TargetID: order, Kind: model.EdgeComposes, FileID: file, Line: &line},
		{SourceID: &user, TargetID: order, Kind: model.EdgeCalls, FileID: file, Line: &line},
		{SourceID: &order, TargetID: user, Kind: model.EdgeInherits, FileID: file}, // derived: no line
	} {
		if _, err := a.WriteEdge(ctx, &e); err != nil {
			t.Fatal(err)
		}
	}

	symbols, err := a.DeclaredSymbols(ctx, []int64{file})
	want := map[int64][]sqlite.DeclaredSymbol{file: {{Name: "User", Qualified: "User", Kind: "class"}, {Name: "Order", Qualified: "Shop::Order", Kind: "class"}}}
	if err != nil || !reflect.DeepEqual(symbols, want) {
		t.Errorf("DeclaredSymbols = %v, %v, want %v", symbols, err, want)
	}
	links, err := a.TypeLinks(ctx, []int64{file})
	wantLinks := map[int64][]sqlite.TypeLink{file: {{Source: "User", Kind: model.EdgeComposes, Target: "Shop::Order"}}}
	if err != nil || !reflect.DeepEqual(links, wantLinks) {
		t.Errorf("TypeLinks = %v, %v, want %v", links, err, wantLinks)
	}
	for path, want := range map[string][]int64{"user.rb": {file}, "user/z.rb": {file}, "v.rb": nil} {
		files, err := a.FilesLinkedTo(ctx, "Order", path, "z.rb")
		if err != nil || !reflect.DeepEqual(files, want) {
			t.Errorf("FilesLinkedTo from %s = %v, %v, want %v", path, files, err, want)
		}
	}
	names, err := a.QualifiedNames(ctx, []string{"Order", "Invoice"})
	if err != nil || !reflect.DeepEqual(names, map[string][]string{"Order": {"Shop::Order"}}) {
		t.Errorf("QualifiedNames = %v, %v, want only Order", names, err)
	}
}

func TestLinkingErrorsOnClosedDB(t *testing.T) {
	ctx := context.Background()
	a := closedAdapter(t)
	calls := map[string]func() error{
		"MarkUnlinked":    func() error { return a.MarkUnlinked(ctx, []int64{1}) },
		"SetFileHashes":   func() error { return a.SetFileHashes(ctx, map[int64]string{1: "h"}) },
		"DeclaredSymbols": func() error { _, err := a.DeclaredSymbols(ctx, []int64{1}); return err },
		"TypeLinks":       func() error { _, err := a.TypeLinks(ctx, []int64{1}); return err },
		"FilesLinkedTo":   func() error { _, err := a.FilesLinkedTo(ctx, "A", "a", "b"); return err },
		"QualifiedNames":  func() error { _, err := a.QualifiedNames(ctx, []string{"A"}); return err },
	}
	for name, call := range calls {
		if call() == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// A hash that cannot be stored must surface, or the update would report files as
// finished that the next one has to do again.
func TestSetFileHashesReportsAFailedWrite(t *testing.T) {
	a := openTestDB(t)
	file := seedFile(t, a, "a.rb", "ruby", "")
	if _, err := a.DB().Exec(`CREATE TRIGGER refuse BEFORE UPDATE ON sense_files BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.SetFileHashes(context.Background(), map[int64]string{file: "h"}); err == nil {
		t.Error("expected the refused write to surface")
	}
}

// A transaction whose context is cancelled midway must still be rolled back, or
// the shared connection stays inside it and later writes are lost.
func TestCancelledTransactionIsRolledBack(t *testing.T) {
	a := openTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	err := a.InTx(ctx, func() error {
		cancel()
		return ctx.Err()
	})
	if err == nil {
		t.Fatal("expected the cancellation to surface")
	}
	if err := a.InTx(context.Background(), func() error { return nil }); err != nil {
		t.Errorf("next transaction: %v", err)
	}
}
