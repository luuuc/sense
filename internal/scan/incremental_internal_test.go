package scan

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/index"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

// TestDeriveIncrementalResolveError covers writeLinks's first error
// guard: resolveAndWriteEdges fails on a closed index and the wrapped error is
// returned before the later passes run. A queued pending edge keeps
// resolveAndWriteEdges from short-circuiting on an empty buffer, so the closed
// index actually fails the symbol load.
func TestDeriveIncrementalResolveError(t *testing.T) {
	t.Parallel()
	h := &harness{
		ctx:          context.Background(),
		idx:          newClosedAdapter(t),
		out:          io.Discard,
		warn:         io.Discard,
		progress:     newProgress(io.Discard, true),
		pendingEdges: []pendingEdge{{SourceID: 1, TargetName: "X", Kind: model.EdgeCalls}},
	}
	var phases PhaseTiming
	if err := h.writeLinks(false, &phases); err == nil {
		t.Fatal("expected error deriving edges on a closed index")
	}
}

// faultPassStore fails what one pass alone uses: raw SQL for the mixins,
// languages for Go interfaces, symbol queries for the tests.
type faultPassStore struct {
	*sqlite.Adapter
	pass string
}

func (f *faultPassStore) DB() *sql.DB {
	db := f.Adapter.DB()
	if f.pass == "expand mixins" {
		_ = db.Close()
	}
	return db
}

func (f *faultPassStore) FileIDsByLanguage(ctx context.Context, lang string) (map[int64]bool, error) {
	if f.pass == "satisfy" && lang == "go" {
		return nil, errors.New("boom")
	}
	return f.Adapter.FileIDsByLanguage(ctx, lang)
}

func (f *faultPassStore) Query(ctx context.Context, filter index.Filter) ([]model.Symbol, error) {
	if f.pass == "associate tests" {
		return nil, errors.New("boom")
	}
	return f.Adapter.Query(ctx, filter)
}

// A live update runs every link pass, and stops at the first that fails, so its
// files stay marked as unfinished.
func TestDeriveIncrementalStopsAtTheFailingPass(t *testing.T) {
	t.Parallel()
	for _, pass := range []string{"expand mixins", "satisfy", "associate tests"} {
		t.Run(pass, func(t *testing.T) {
			adapter := openIndex(t, t.TempDir())
			t.Cleanup(func() { _ = adapter.Close() })
			h := newWalkHarness(&faultPassStore{adapter, pass})
			h.touchedLanguages = map[string]bool{"go": true}
			h.indexedFiles = []indexedFile{{ID: 1, Path: "foo.go", Language: "go"}}
			h.unwritten = []indexedFile{{ID: 2, Path: "foo_test.go", Language: "go"}}
			var phases PhaseTiming
			if err := h.writeLinks(false, &phases); err == nil || !strings.Contains(err.Error(), pass) {
				t.Errorf("err = %v, want it to name %q", err, pass)
			}
		})
	}
}

// A failure while the macro links are rebuilt must leave the old ones in place:
// the pass deletes them first.
func TestExpandMixinsFailureKeepsTheOldLinks(t *testing.T) {
	t.Parallel()
	for name, breakIt := range map[string]string{
		"deleting": `CREATE TRIGGER refuse BEFORE DELETE ON sense_edges BEGIN SELECT RAISE(ABORT, 'refused'); END`,
		"reading":  `ALTER TABLE sense_symbols RENAME COLUMN qualified TO other`,
		"writing":  `CREATE TRIGGER refuse BEFORE INSERT ON sense_edges BEGIN SELECT RAISE(ABORT, 'refused'); END`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeSource(t, dir, "macro.rb", "module M\n  def acts_as_filed\n    Filing.all\n  end\nend\n")
			writeSource(t, dir, "filing.rb", "class Filing\nend\n")
			writeSource(t, dir, "note.rb", "class Note\n  acts_as_filed\nend\n")
			if _, err := Run(context.Background(), Options{Root: dir, Output: io.Discard, Warnings: io.Discard}); err != nil {
				t.Fatal(err)
			}
			adapter := openIndex(t, dir)
			t.Cleanup(func() { _ = adapter.Close() })
			if _, err := adapter.DB().Exec(breakIt); err != nil {
				t.Fatal(err)
			}
			if err := newWalkHarness(adapter).expandMixins(); err == nil {
				t.Fatal("expected an error")
			}
			links, err := adapter.EdgesOfKind(context.Background(), model.EdgeComposes)
			if err != nil || len(links) != 1 {
				t.Errorf("composes links = %d, %v, want the 1 from before", len(links), err)
			}
		})
	}
}

func TestAMacroLinksModelsToClassesOnly(t *testing.T) {
	t.Parallel()
	for qualified, want := range map[string]bool{
		"Attachment":                       true,
		"Acts::Attachment":                 true,
		"Attachment#save":                  false,
		"Attachment.table_name":            false,
		"Acts::Watchable::ClassMethods":    false,
		"Acts::Watchable::InstanceMethods": false,
		"helper":                           false,
		"":                                 false,
	} {
		if got := isCollaboratorTarget(qualified); got != want {
			t.Errorf("isCollaboratorTarget(%q) = %v, want %v", qualified, got, want)
		}
	}
}
