package scan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"testing"

	"golang.org/x/sync/errgroup"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/ignore"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

// scanned indexes files in a fresh tree and returns the open index.
func scanned(t *testing.T, files map[string]string) (string, *sqlite.Adapter) {
	t.Helper()
	dir := t.TempDir()
	for rel, text := range files {
		writeSource(t, dir, rel, text)
	}
	if _, err := Run(context.Background(), Options{Root: dir, Output: io.Discard, Warnings: io.Discard}); err != nil {
		t.Fatal(err)
	}
	idx := openIndex(t, dir)
	t.Cleanup(func() { _ = idx.Close() })
	return dir, idx
}

// updated writes after over the tree and brings the index up to date.
func updated(t *testing.T, dir string, idx indexStore, after map[string]string) (*harness, error) {
	t.Helper()
	h := newWalkHarness(idx)
	h.root = dir
	matcher, err := ignore.Build(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.matcher = matcher
	for rel, text := range after {
		writeSource(t, dir, rel, text)
	}
	if err := h.processFiles(dir, slices.Sorted(maps.Keys(after)), nil); err != nil {
		return h, err
	}
	if err := h.resolveLinks(); err != nil {
		return h, err
	}
	return h, h.finishUpdate()
}

// rewritten lists the untouched files whose links the update wrote again.
func (h *harness) rewritten() []string {
	var out []string
	for rel, f := range h.known {
		if h.relinkedIDs[f.ID] && slices.Contains(h.changedFileIDs, f.ID) {
			out = append(out, rel)
		}
	}
	slices.Sort(out)
	return out
}

func everyFile(*fileResult) bool { return true }

var shop = map[string]string{
	"order.rb":  "class Order\n  def ship\n  end\nend\n",
	"user.rb":   "class User\n  def go\n    Order.new.ship\n  end\nend\n",
	"hopes.rb":  "class Hopes\n  def go(parcel)\n    parcel.pack\n  end\nend\n",
	"extra.rb":  "class Extra\n  def go(parcel)\n    parcel.ship\n    parcel.pack\n  end\nend\n",
	"stays.rb":  "class Stays\n  def go(x)\n    x.pack(Order)\n    Local.pack\n  end\nend\nclass Local\n  def self.pack\n  end\nend\n",
	"nobody.rb": "class Nobody\nend\n",
}

const orderPacks = "class Order\n  def ship\n  end\n  def pack\n  end\nend\n"

func TestAnUpdateWritesOnlyTheFilesWhoseLinksChange(t *testing.T) {
	dir, idx := scanned(t, map[string]string{
		"a.rb":     shop["order.rb"], // the first file wins, so its pack will be the one meant
		"hopes.rb": shop["hopes.rb"],
		// Names pack too, but in a call that already finds its own class's.
		"local.rb": "class Local\n  def pack\n  end\n  def go\n    self.pack\n  end\nend\n",
	})
	h, err := updated(t, dir, idx, map[string]string{"a.rb": orderPacks})
	if err != nil {
		t.Fatal(err)
	}
	if !h.touched["local.rb"] {
		t.Error("local.rb was not looked at")
	}
	if got := h.rewritten(); !slices.Equal(got, []string{"hopes.rb"}) {
		t.Errorf("rewrote %v, want only hopes.rb", got)
	}
}

// An index from a version that kept no references gets those of each file the
// first time an update reads it.
func TestReferencesAreFilledInAsFilesAreRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, damage := range map[string]string{
		"none kept": `DELETE FROM sense_file_refs`,
		"damaged":   `UPDATE sense_file_refs SET data = x'00'`,
		// An older Sense wrote the file since, and left these behind.
		"of another version of the file": `UPDATE sense_file_refs SET hash = 'old'`,
	} {
		t.Run(name, func(t *testing.T) {
			dir, idx := scanned(t, shop)
			if _, err := idx.DB().Exec(damage); err != nil {
				t.Fatal(err)
			}
			h, err := updated(t, dir, idx, map[string]string{"order.rb": orderPacks})
			if err != nil {
				t.Fatal(err)
			}
			if got := h.rewritten(); !slices.Contains(got, "hopes.rb") {
				t.Errorf("rewrote %v, want hopes.rb among them", got)
			}
			known, err := idx.FileHashMap(ctx)
			if err != nil {
				t.Fatal(err)
			}
			files, missing, err := h.loadStored([]string{"hopes.rb", "nobody.rb"}, known, everyFile)
			if err != nil || len(files) != 1 || files[0].fr.Rel != "hopes.rb" || !slices.Equal(missing, []string{"nobody.rb"}) {
				t.Errorf("stored = %d files, missing %v, %v, want hopes.rb stored and nobody.rb missing", len(files), missing, err)
			}
		})
	}
}

// The symbols of a file may have been written again since its references were.
func TestReferencesToSymbolsTheIndexLacksAreNotUsed(t *testing.T) {
	t.Parallel()
	dir, idx := scanned(t, shop)
	if _, err := idx.DB().Exec(`DELETE FROM sense_symbols WHERE qualified = 'Hopes#go'`); err != nil {
		t.Fatal(err)
	}
	if _, err := updated(t, dir, idx, map[string]string{"order.rb": orderPacks}); err != nil {
		t.Fatal(err)
	}
	var links int
	if err := idx.DB().QueryRow(`SELECT count(*) FROM sense_edges e JOIN sense_symbols s ON s.id = e.source_id
		JOIN sense_symbols t ON t.id = e.target_id WHERE s.qualified = 'Hopes#go' AND t.qualified = 'Order#pack'`).Scan(&links); err != nil || links != 1 {
		t.Errorf("links from Hopes#go to Order#pack = %d, %v, want 1", links, err)
	}
}

// What is stored of a file must give the resolver what a parse gives it.
func TestStoredReferencesEqualParsedOnes(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"a.rb":    "module Box\n  class A < Base\n    include Tools\n    has_many :orders\n    def go\n      Order.new.ship\n    end\n  end\nend\n",
		"a.go":    "package a\n\nimport \"example.com/app/b\"\n\ntype A struct{ b.Base; f b.Field }\n\nfunc (a *A) Go() { b.Run() }\n",
		"A.cs":    "using Shop.Orders;\nusing Json = System.Text.Json;\nusing static System.Math;\nnamespace Shop;\nclass A : IOrder {\n  void Go(IOrderService s) { s.Ship(); }\n}\n",
		"A.kt":    "package shop\n\nimport shop.orders.Order as O\n\nclass A(val o: O) : Base() {\n  fun go() { o.ship() }\n}\n",
		"a.rs":    "use crate::repo::OrderRepo;\npub struct App { pub orders: OrderRepo }\nfn go(app: App) { app.orders.insert(); }\n",
		"a.ts":    "import { Order } from './order'\nexport class A extends Order {\n  go() { return new Order().ship() }\n}\n",
		"a.py":    "from shop import Order\n\nclass A(Order):\n    def go(self):\n        return Order().ship()\n",
		"A.swift": "import Kit\nclass A: Base {\n  weak var o: Order?\n  func go() { o?.ship(for: 1) }\n}\n",
	}
	dir, idx := scanned(t, files)
	h := newWalkHarness(idx)
	h.root = dir
	known, err := idx.FileHashMap(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	rels := slices.Sorted(maps.Keys(files))
	stored, missing, err := h.loadStored(rels, known, everyFile)
	if err != nil || len(missing) > 0 {
		t.Fatalf("missing %v, %v", missing, err)
	}
	for i, f := range stored {
		fr := parsed(h, dir, rels[i])
		if len(fr.Edges) == 0 {
			t.Errorf("%s: test setup: it has no references", fr.Rel)
		}
		wantRefs, wantParents := pendingLinks(f.id, fr, f.symbolIDs)
		refs, parents := pendingLinks(f.id, f.fr, f.symbolIDs)
		if !reflect.DeepEqual(refs, wantRefs) || !reflect.DeepEqual(parents, wantParents) {
			t.Errorf("%s: stored %+v %+v\nparsed %+v %+v", fr.Rel, refs, parents, wantRefs, wantParents)
		}
	}
}

// The compressor is used again from one file to the next, and by scans that run
// at the same time: each file must still read back as itself.
func TestStoredReferencesOfOneFileDoNotReachAnother(t *testing.T) {
	t.Parallel()
	var files []*fileResult
	for i := range 40 {
		fr := &fileResult{}
		for j := range 1 + i*7%23 {
			name := fmt.Sprintf("Box%d#go%d", i, j)
			fr.Symbols = append(fr.Symbols, extract.EmittedSymbol{Qualified: name, ParentQualified: fmt.Sprintf("Box%d", i), Kind: model.KindMethod})
			fr.Edges = append(fr.Edges, extract.EmittedEdge{SourceQualified: name, TargetQualified: fmt.Sprintf("ship%d", j), Kind: model.EdgeCalls, Line: &j})
		}
		files = append(files, fr)
	}
	var g errgroup.Group
	for range 8 {
		g.Go(func() error {
			for _, fr := range files {
				back, err := decodeRefs(encodeRefs(fr))
				if err != nil || !reflect.DeepEqual(back.Symbols, fr.Symbols) || !reflect.DeepEqual(back.Edges, fr.Edges) {
					return fmt.Errorf("%s: read back %+v, %v", fr.Symbols[0].ParentQualified, back, err)
				}
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		t.Error(err)
	}
}

// JSON cannot hold every name of a file in another encoding.
func TestAFileInAnotherEncodingIsReadAgainEachTime(t *testing.T) {
	t.Parallel()
	dir, idx := scanned(t, map[string]string{"a.rb": "# caf\xe9\nclass A\n  def go\n    Order.new\n  end\nend\n"})
	h := newWalkHarness(idx)
	h.root = dir
	known, err := idx.FileHashMap(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if files, missing, err := h.loadStored([]string{"a.rb"}, known, everyFile); err != nil || len(files) != 0 || len(missing) != 1 {
		t.Errorf("stored %d, missing %v, %v, want it missing", len(files), missing, err)
	}
}

// An index may hold files of a language this version of Sense does not read.
func TestAFileOfAnUnknownLanguageIsNotReadBack(t *testing.T) {
	t.Parallel()
	dir, idx := scanned(t, shop)
	if _, err := idx.DB().Exec(`UPDATE sense_files SET path = 'hopes.gone' WHERE path = 'hopes.rb'`); err != nil {
		t.Fatal(err)
	}
	writeSource(t, dir, "hopes.gone", shop["hopes.rb"])
	h, err := updated(t, dir, idx, map[string]string{"order.rb": orderPacks})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.rewritten(); slices.Contains(got, "hopes.gone") {
		t.Errorf("rewrote %v, want hopes.gone left alone", got)
	}
}

// faultRecheckStore fails one named call of the comparison.
type faultRecheckStore struct {
	*sqlite.Adapter
	fail string
	// after lets that many calls through first.
	after int
}

func (f *faultRecheckStore) err(name string) error {
	if name != f.fail {
		return nil
	}
	if f.after--; f.after >= 0 {
		return nil
	}
	return errLinking
}

func (f *faultRecheckStore) SetFileRefs(ctx context.Context, id int64, hash string, data []byte) error {
	if err := f.err("SetFileRefs"); err != nil {
		return err
	}
	return f.Adapter.SetFileRefs(ctx, id, hash, data)
}

func (f *faultRecheckStore) FileRefs(ctx context.Context, ids []int64) (map[int64]sqlite.StoredRefs, error) {
	if err := f.err("FileRefs"); err != nil {
		return nil, err
	}
	return f.Adapter.FileRefs(ctx, ids)
}

func (f *faultRecheckStore) SymbolIDs(ctx context.Context, ids []int64) (map[int64]map[string]int64, error) {
	if err := f.err("SymbolIDs"); err != nil {
		return nil, err
	}
	return f.Adapter.SymbolIDs(ctx, ids)
}

func (f *faultRecheckStore) LinksFrom(ctx context.Context, ids []int64) (map[int64][]model.Edge, error) {
	if err := f.err("LinksFrom"); err != nil {
		return nil, err
	}
	return f.Adapter.LinksFrom(ctx, ids)
}

func (f *faultRecheckStore) CallTypes(ctx context.Context, ids []int64) (map[int64]map[sqlite.CallType]bool, error) {
	if err := f.err("CallTypes"); err != nil {
		return nil, err
	}
	return f.Adapter.CallTypes(ctx, ids)
}

func (f *faultRecheckStore) DeleteParsedEdges(ctx context.Context, ids []int64) error {
	if err := f.err("DeleteParsedEdges"); err != nil {
		return err
	}
	return f.Adapter.DeleteParsedEdges(ctx, ids)
}

// An update that cannot compare a file's links must not call it done.
func TestAnUpdateStopsWhenItCannotCompareLinks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		call  string
		after int
	}{{"FileRefs", 0}, {"SymbolIDs", 0}, {"LinksFrom", 0}, {"CallTypes", 0}, {"DeleteParsedEdges", 1}} {
		t.Run(tc.call, func(t *testing.T) {
			dir, idx := scanned(t, shop)
			_, err := updated(t, dir, &faultRecheckStore{idx, tc.call, tc.after}, map[string]string{"order.rb": orderPacks})
			if !errors.Is(err, errLinking) {
				t.Errorf("err = %v, want the injected one", err)
			}
		})
	}
}

// Without its references a file would be parsed on every update, so failing to
// store them fails the file like any other write.
func TestAFileWhoseReferencesCannotBeStoredIsLeftForTheNextUpdate(t *testing.T) {
	t.Parallel()
	dir, idx := scanned(t, shop)
	h, err := updated(t, dir, &faultRecheckStore{Adapter: idx, fail: "SetFileRefs"}, map[string]string{"nobody.rb": "class Somebody\nend\n"})
	if err != nil || !slices.Equal(h.failed, []string{"nobody.rb"}) {
		t.Errorf("failed = %v, %v, want nobody.rb", h.failed, err)
	}
}

// An untouched file that mixes in a module gets its link when the module
// appears, and loses it when the module goes, though nobody edited the file.
func TestAnUntouchedFileFollowsTheModuleItMixesIn(t *testing.T) {
	t.Parallel()
	dir, idx := scanned(t, map[string]string{
		"order.rb": "class Order\n  include Payable\nend\n",
		"other.rb": "class Other\nend\n",
	})
	mixed := func() (n int) {
		t.Helper()
		if err := idx.DB().QueryRow(`SELECT count(*) FROM sense_edges e JOIN sense_symbols s ON s.id = e.source_id
			JOIN sense_symbols t ON t.id = e.target_id
			WHERE s.qualified = 'Order' AND t.qualified = 'Payable' AND e.kind = 'includes'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, tc := range []struct {
		name, text string
		want       int
	}{
		{"the module appears", "module Payable\n  def pay\n  end\nend\n", 1},
		{"the module goes", "module Refundable\nend\n", 0},
	} {
		h, err := updated(t, dir, idx, map[string]string{"payable.rb": tc.text})
		if err != nil {
			t.Fatal(err)
		}
		if got := mixed(); got != tc.want {
			t.Errorf("%s: %d links from Order to Payable, want %d (rewrote %v)", tc.name, got, tc.want, h.rewritten())
		}
	}
}

func TestAnUpdateThatCannotLinkAMixinSaysSo(t *testing.T) {
	t.Parallel()
	dir, idx := scanned(t, map[string]string{"order.rb": "class Order\n  include Payable\nend\n", "other.rb": "class Other\nend\n"})
	refuse(t, idx, "INSERT ON sense_edges WHEN NEW.kind = 'includes'")
	if _, err := updated(t, dir, idx, map[string]string{"payable.rb": "module Payable\nend\n"}); err == nil {
		t.Error("the update passed for complete without the link")
	}
	if owed, err := idx.HasUnfinishedFiles(context.Background()); !owed || err != nil {
		t.Errorf("unfinished = %v, %v, want order.rb left for the next update", owed, err)
	}
}
