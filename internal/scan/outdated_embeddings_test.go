package scan_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/scan/scantest"
	"github.com/luuuc/sense/internal/sqlite"
)

// An update leaves pending exactly the symbols whose embedded text it changed.
func TestOnlyChangedTextIsEmbeddedAgain(t *testing.T) {
	useFakeEmbedder(t)
	const (
		billing = "app/services/billing.rb"
		notes   = "app/models/concerns/notes.rb"
		order   = "app/models/order.rb"
	)
	for _, tc := range []struct {
		name, file, text string
		want             []string
	}{
		{"an edited body", billing,
			"class Billing\n  def call\n    Order.new.close\n    puts 1\n  end\n\n  def refund\n  end\nend\n",
			[]string{"Billing#call"}},
		{"lines that only move", billing,
			"# A comment.\n\nclass Billing\n  def call\n    Order.new.close\n  end\n\n  def refund\n  end\nend\n",
			nil},
		{"a new method, listed by its class", billing,
			"class Billing\n  def call\n    Order.new.close\n  end\n\n  def refund\n  end\n\n  def void\n  end\nend\n",
			[]string{"Billing", "Billing#void"}},
		{"a module another file now includes", order,
			"class Order < ApplicationRecord\n  include Notes\n  belongs_to :user\n  has_many :line_items\n\n  def close\n    Billing.new.call\n  end\nend\n",
			[]string{"Notes", "Order"}},
	} {
		for how, update := range updates {
			t.Run(tc.name+" by "+how, func(t *testing.T) {
				tree := newRandomTree(t, 0)
				tree.repo.Write(billing, "class Billing\n  def call\n    Order.new.close\n  end\n\n  def refund\n  end\nend\n")
				tree.repo.Write(notes, "module Notes\n  def note\n  end\nend\n")
				tree.updateByScan()
				if got := tree.pending(); len(got) > 0 {
					t.Fatalf("pending after the first scan: %v", got)
				}
				tree.repo.Write(tc.file, tc.text)
				update(tree, tc.file)
				if got := tree.pending(); !slices.Equal(got, tc.want) {
					t.Errorf("pending = %v, want %v", got, tc.want)
				}
			})
		}
	}
}

// An index written by an older version has no record of its texts. Only an
// edited file is embedded again, not the ones linked again because of it.
func TestEmbeddingsWithoutARecordWaitForAnEdit(t *testing.T) {
	useFakeEmbedder(t)
	const billing = "app/services/billing.rb"
	for how, update := range updates {
		t.Run(how, func(t *testing.T) {
			tree := newRandomTree(t, 0)
			tree.updateByScan()
			idx := tree.open(".sense")
			if _, err := idx.DB().Exec(`DROP TABLE sense_embedding_texts`); err != nil {
				t.Fatal(err)
			}
			_ = idx.Close()

			// The new name makes order.rb, which calls it, linked again.
			tree.repo.Write(billing, "class Billing\n  def call\n    Order.new.close\n  end\n\n  def close\n  end\nend\n")
			update(tree, billing)
			if got, want := tree.pending(), []string{"Billing", "Billing#call", "Billing#close"}; !slices.Equal(got, want) {
				t.Errorf("pending = %v, want %v", got, want)
			}
		})
	}
}

// A scan that only drops a file can outdate the text of another: a module lists
// who includes it. It must say so, though no file changed.
func TestARemovalReportsTheEmbeddingItOutdates(t *testing.T) {
	useFakeEmbedder(t)
	tree := newRandomTree(t, 0)
	const memo = "app/models/memo.rb"
	tree.repo.Write("app/models/concerns/notes.rb", "module Notes\nend\n")
	tree.repo.Write(memo, "class Memo\n  include Notes\nend\n")
	tree.updateByScan()

	tree.remove(memo)
	res, idx := tree.repo.Scan(scan.Options{EmbeddingsEnabled: true})
	if got, want := tree.pending(), []string{"Notes"}; !slices.Equal(got, want) {
		t.Fatalf("pending = %v, want %v", got, want)
	}
	mark, err := idx.ReadMeta(context.Background(), "embedding_watermark")
	if res.EmbeddingDebt != 1 || mark == "" || err != nil {
		t.Errorf("debt = %d, mark = %q, %v, want 1 and a mark", res.EmbeddingDebt, mark, err)
	}
}

// The background embedder reads the first lines of a function from disk, so it
// can meet an edit the index does not hold yet. What it records must be what it
// read: the update then keeps an embedding that already fits, and drops one made
// from lines that moved.
func TestAnEditMetByTheEmbedderFirst(t *testing.T) {
	useFakeEmbedder(t)
	const billing = "app/services/billing.rb"
	base := newRandomTree(t, 0)
	base.repo.Scan(scan.Options{EmbeddingsEnabled: true}) // leaves all pending
	for name, tc := range map[string]struct {
		text string
		want []string
	}{
		"in place":    {"class Billing\n  def call\n    Order.new.close # at last\n  end\nend\n", nil},
		"lines moved": {"# A comment.\n\nclass Billing\n  def call\n    Order.new.close\n  end\nend\n", []string{"Billing#call"}},
	} {
		for how, update := range updates {
			t.Run(name+" by "+how, func(t *testing.T) {
				t.Parallel()
				tree := base.clone(t)
				tree.repo.Write(billing, tc.text)
				tree.embedPending()
				update(tree, billing)
				got := slices.DeleteFunc(tree.pending(), func(s string) bool { return s != "Billing#call" })
				if !slices.Equal(got, tc.want) {
					t.Errorf("pending = %v, want %v", got, tc.want)
				}
				tree.embedPending()
				if diff := diffLines(tree.rebuilt(), tree.dump(".sense")); len(diff) > 0 {
					t.Errorf("differs from a rebuild: %v", diff)
				}
			})
		}
	}
}

// updates are the two ways to index one edited file, without embedding it.
var updates = map[string]func(*randomTree, string){
	"scan": func(r *randomTree, _ string) { r.repo.Scan(scan.Options{EmbeddingsEnabled: true}) },
	"live": func(r *randomTree, file string) {
		if err := r.runLive(context.Background(), []string{file}, nil); err != nil {
			r.t.Fatalf("live update: %v", err)
		}
	},
}

// pending names the symbols without an embedding, sorted.
func (r *randomTree) pending() []string {
	idx := r.open(".sense")
	defer func() { _ = idx.Close() }()
	syms, err := idx.SymbolsWithoutEmbeddings(context.Background())
	if err != nil {
		r.t.Fatalf("pending: %v", err)
	}
	var names []string
	for _, s := range syms {
		names = append(names, s.Qualified)
	}
	slices.Sort(names)
	return names
}

// The mark that work is left stays when it cannot be cleared, and the caller
// hears of it.
func TestEmbedPendingReportsAMarkItCannotClear(t *testing.T) {
	useFakeEmbedder(t)
	repo := scantest.NewRepo(t, map[string]string{"a.rb": "class A\nend\n"})
	repo.Scan(scan.Options{})
	idx, err := sqlite.Open(context.Background(), filepath.Join(repo.Root, ".sense", "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()
	if err := idx.WriteMeta(context.Background(), "embedding_watermark", "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.DB().Exec(`CREATE TRIGGER refuse BEFORE DELETE ON sense_meta BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	if n, err := scan.EmbedPending(context.Background(), idx, repo.Root); err == nil || n == 0 {
		t.Errorf("EmbedPending = %d, %v, want what it embedded and the refusal", n, err)
	}
}
