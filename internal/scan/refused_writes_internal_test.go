package scan

import (
	"context"
	"errors"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/sqlite"
)

// Each pass that rewrites part of the index says so when the database refuses,
// rather than leave the old rows behind without a word.
func TestRefusedWritesAreReported(t *testing.T) {
	t.Parallel()
	vector := func(h *harness) error {
		syms, err := h.idx.SymbolsWithoutEmbeddings(h.ctx)
		if err != nil {
			return err
		}
		return h.writeEmbeddingChunk(syms[:1], h.embedInputs(syms[:1]), [][]float32{{1}}, nil)
	}
	naming := (*harness).namingConventionEdges
	for name, tc := range map[string]struct {
		on  string
		run func(*harness) error
	}{
		"a vector":                 {"INSERT ON sense_embeddings", vector},
		"what a vector is made of": {"INSERT ON sense_embedding_texts", vector},
		"a removed naming link":    {"DELETE ON sense_edges", naming},
		"a new naming link":        {"INSERT ON sense_edges", naming},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeSource(t, dir, "order.rb", "class Order\nend\n")
			writeSource(t, dir, "orders_controller.rb", "class OrdersController\nend\n")
			if _, err := Run(context.Background(), Options{Root: dir, Output: io.Discard, Warnings: io.Discard}); err != nil {
				t.Fatal(err)
			}
			adapter := openIndex(t, dir)
			defer func() { _ = adapter.Close() }()
			refuse(t, adapter, tc.on)
			h := newWalkHarness(adapter)
			if err := tc.run(h); err == nil || !strings.Contains(err.Error(), "refused") {
				t.Errorf("err = %v, want the refusal", err)
			}
		})
	}
}

// A macro whose class cannot be read must not pass for a macro without classes.
func TestADamagedMacroLinkIsReported(t *testing.T) {
	t.Parallel()
	adapter := newOpenAdapter(t)
	if _, err := adapter.DB().Exec(`PRAGMA legacy_alter_table = ON;
		ALTER TABLE sense_symbols RENAME TO intact; ALTER TABLE sense_edges RENAME TO intact_edges;
		CREATE VIEW sense_symbols AS SELECT 1 AS id, 'acts_as_paid' AS name, NULL AS qualified;
		CREATE VIEW sense_edges AS SELECT 1 AS source_id, 1 AS target_id, 1 AS line`); err != nil {
		t.Fatal(err)
	}
	if _, err := newWalkHarness(adapter).macroCollaborators(); err == nil {
		t.Error("expected an error")
	}
}

// cancelledBeforeSearch cancels the update at its last question before the search for
// files to link again.
type cancelledBeforeSearch struct {
	*sqlite.Adapter
	cancel context.CancelFunc
}

func (c *cancelledBeforeSearch) TypeLinks(ctx context.Context, ids []int64) (map[int64][]sqlite.TypeLink, error) {
	defer c.cancel()
	return c.Adapter.TypeLinks(ctx, ids)
}

// A search cut short finds too few files, so it must not count as an answer.
func TestACancelledSearchForFilesStopsTheUpdate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeSource(t, dir, "order.rb", "class Order\nend\n")
	writeSource(t, dir, "user.rb", "Order.new.ship\n")
	if _, err := Run(context.Background(), Options{Root: dir, Output: io.Discard, Warnings: io.Discard}); err != nil {
		t.Fatal(err)
	}
	adapter := openIndex(t, dir)
	defer func() { _ = adapter.Close() }()
	before, err := adapter.FileHashMap(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := newWalkHarness(&cancelledBeforeSearch{adapter, cancel})
	h.ctx, h.root = ctx, dir
	writeSource(t, dir, "order.rb", "class Order\n  def ship\n  end\nend\n")
	if err := h.processFiles(dir, []string{"order.rb"}, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the cancellation", err)
	}
	after, err := adapter.FileHashMap(context.Background())
	if err != nil || !maps.Equal(before, after) {
		t.Errorf("files = %v, %v, want them untouched: %v", after, err, before)
	}
}

// A scan goes on without the project description, and warns.
func TestAScanWarnsWhenItCannotStoreTheDescription(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeSource(t, dir, "a.rb", "class A\nend\n")
	scanned := func() string {
		var warnings strings.Builder
		if _, err := Run(context.Background(), Options{Root: dir, Output: io.Discard, Warnings: &warnings}); err != nil {
			t.Fatal(err)
		}
		return warnings.String()
	}
	scanned()
	adapter := openIndex(t, dir)
	refuse(t, adapter, "INSERT ON sense_meta WHEN NEW.key = 'project_description'")
	_ = adapter.Close()
	writeSource(t, dir, "README.md", "# Shop\n\nSells things to people who like things.\n")
	writeSource(t, dir, "b.rb", "class B\nend\n")
	if got := scanned(); !strings.Contains(got, "store project description") {
		t.Errorf("warnings = %q", got)
	}
}

func refuse(t *testing.T, a *sqlite.Adapter, on string) {
	t.Helper()
	if _, err := a.DB().Exec("CREATE TRIGGER refuse BEFORE " + on + " BEGIN SELECT RAISE(ABORT, 'refused'); END"); err != nil {
		t.Fatal(err)
	}
}
