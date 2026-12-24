package scan_test

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/scan/scantest"
)

// dyingContext is cancelled once it has been consulted a given number of times,
// so an update stops at a chosen point. Every database call consults it.
type dyingContext struct {
	context.Context
	cancel context.CancelFunc
	calls  atomic.Int64
	last   int64
}

func newDyingContext(last int64) *dyingContext {
	ctx, cancel := context.WithCancel(context.Background())
	return &dyingContext{Context: ctx, cancel: cancel, last: last}
}

func (c *dyingContext) Done() <-chan struct{} {
	if c.calls.Add(1) > c.last {
		c.cancel()
	}
	return c.Context.Done()
}

const interruptions = 24

// An update that dies at any point is finished by the next one, whatever that
// one is about.
func TestInterruptedUpdateIsFinishedByTheNext(t *testing.T) {
	useFakeEmbedder(t)
	base := newRandomTree(t, 0)
	base.updateByScan()
	before := base.dump(".sense")

	updates := map[string]func(*randomTree, context.Context, []string, []string) error{
		"scan": func(r *randomTree, ctx context.Context, _, _ []string) error {
			_, err := scan.Run(ctx, scan.Options{Root: r.repo.Root, Output: io.Discard, Warnings: io.Discard})
			return err
		},
		"live": (*randomTree).runLive,
	}
	for name, update := range updates {
		// How many times an update that is left alone consults its context.
		whole := newDyingContext(1 << 40)
		tree := base.clone(t)
		changed, removed := tree.moveThings()
		if err := update(tree, whole, changed, removed); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for i := range int64(interruptions) {
			at := whole.calls.Load() * i / interruptions
			t.Run(fmt.Sprintf("%s/%d", name, at), func(t *testing.T) {
				t.Parallel()
				tree := base.clone(t)
				changed, removed := tree.moveThings()
				// At the very end only warnings are left to give, so there it may
				// succeed.
				if err := update(tree, newDyingContext(at), changed, removed); err == nil && i < interruptions*3/4 {
					t.Fatal("the update was not interrupted")
				}
				// It died before it recorded anything: the next update is still
				// told of the changes. After that, it has to know by itself.
				if !tree.unmarked() || !slices.Equal(tree.dump(".sense"), before) {
					changed, removed = nil, nil
				}
				tree.repo.Write("src/other.ts", "export function other() {}\n")
				changed = append(changed, "src/other.ts")
				if err := update(tree, context.Background(), changed, removed); err != nil {
					t.Fatalf("next update: %v", err)
				}
				var links []string
				for _, d := range diffLines(tree.rebuilt(), tree.dump(".sense")) {
					if !strings.Contains(d, " embedding ") {
						links = append(links, d)
					}
				}
				if len(links) > 0 {
					t.Errorf("differs from a rebuild:\n  %s", strings.Join(links, "\n  "))
				}
			})
		}
	}
}

// Updates of both kinds may die one after another, each on top of what the last
// one left, while the tree goes on changing. A scan that is let through still
// gives the index a rebuild does, embeddings included.
func TestAScanFinishesARunOfInterruptedUpdates(t *testing.T) {
	useFakeEmbedder(t)
	for seed := range uint64(3) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			tree := newRandomTree(t, 100+seed)
			tree.updateByScan()
			points := rand.New(rand.NewPCG(seed, 0))
			died := 0
			for range 3 {
				var ops []string
				for i := range 3 {
					before := tree.indexable()
					ops = append(ops, tree.change()...)
					ctx := newDyingContext(int64(points.IntN(900)))
					var err error
					if i%2 == 0 {
						changed, removed := changesBetween(before, tree.indexable())
						err = tree.runLive(ctx, changed, removed)
					} else {
						_, err = scan.Run(ctx, scan.Options{Root: tree.repo.Root, Output: io.Discard, Warnings: io.Discard, EmbeddingsEnabled: true})
					}
					if err != nil {
						died++
					}
				}
				tree.mend()
				tree.updateByScan()
				if diff := diffLines(tree.rebuilt(), tree.dump(".sense")); len(diff) > 0 {
					t.Errorf("after %s, differs from a rebuild:\n  %s", strings.Join(ops, ", "), strings.Join(diff, "\n  "))
				}
			}
			if died < 4 {
				t.Errorf("only %d of 9 updates were interrupted", died)
			}
		})
	}
}

// A file the index refuses keeps the links it had. The update goes on without
// it and leaves it unfinished, so the next one writes it, edited or not.
func TestAFileThatCouldNotBeWrittenIsDoneByTheNextUpdate(t *testing.T) {
	useFakeEmbedder(t)
	const order = "app/models/order.rb" // its method close is called by Billing
	base := newRandomTree(t, 0)
	base.updateByScan()
	for how, update := range updates {
		for name, class := range map[string]string{"the edited file": "Order", "a file linked again": "Billing"} {
			t.Run(name+" by "+how, func(t *testing.T) {
				t.Parallel()
				tree := base.clone(t)
				idx := tree.open(".sense")
				defer func() { _ = idx.Close() }()
				if _, err := idx.DB().Exec(`CREATE TRIGGER refuse BEFORE INSERT ON sense_symbols
					WHEN NEW.qualified = '` + class + `' BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
					t.Fatal(err)
				}
				tree.repo.Write(order, strings.Replace(tree.read(order), "def close", "def shut", 1))
				update(tree, order)
				if _, err := idx.DB().Exec(`DROP TRIGGER refuse`); err != nil {
					t.Fatal(err)
				}
				want := tree.rebuilt()
				if len(diffLines(want, tree.dump(".sense"))) == 0 {
					t.Fatal("test setup: nothing was refused")
				}
				tree.updateByScan()
				if diff := diffLines(want, tree.dump(".sense")); len(diff) > 0 {
					t.Errorf("differs from a rebuild:\n  %s", strings.Join(diff, "\n  "))
				}
			})
		}
	}
}

// A live update may meet a file edited since, which its own update has yet to
// report. It must leave that file alone: written now as a file merely linked
// again, its new names would never reach the files that mention them.
func TestAnEditNotReportedYetWaitsForItsOwnUpdate(t *testing.T) {
	useFakeEmbedder(t)
	const billing, order, late = "app/services/billing.rb", "app/models/order.rb", "app/services/late.rb"
	tree := newRandomTree(t, 0)
	tree.repo.Write(late, "class Late\n  def call\n    Billing.new.refund\n  end\nend\n")
	tree.updateByScan()

	tree.repo.Write(order, strings.Replace(tree.read(order), "def close", "def shut", 1))
	tree.repo.Write(billing, "class Billing\n  def call\n    Order.new.close\n  end\n\n  def refund\n  end\nend\n")
	for _, reported := range []string{order, billing} {
		if err := tree.runLive(context.Background(), []string{reported}, nil); err != nil {
			t.Fatal(err)
		}
	}
	tree.embedPending()
	if diff := diffLines(tree.rebuilt(), tree.dump(".sense")); len(diff) > 0 {
		t.Errorf("differs from a rebuild:\n  %s", strings.Join(diff, "\n  "))
	}
}

// moveThings makes changes other files' links depend on: a class moved, one
// renamed, a new one in reach of an existing call, and a file deleted.
func (r *randomTree) moveThings() (changed, removed []string) {
	r.move("app/models/order.rb", "app/models/shop/order.rb")
	r.move("src/http.ts", "src/net/http.ts")
	r.renameFunction("py/m1.py")
	r.repo.Write("src/http.ts", "export function fetchAll() {\n  return 2\n}\n")
	r.remove("app/models/line_item.rb")
	return []string{"app/models/shop/order.rb", "py/m1.py", "src/http.ts", "src/net/http.ts"},
		[]string{"app/models/line_item.rb", "app/models/order.rb"}
}

// clone copies the tree and its index into a new folder.
func (r *randomTree) clone(t *testing.T) *randomTree {
	c := *r
	c.t = t
	c.repo = scantest.NewRepo(t, nil)
	if err := os.CopyFS(c.repo.Root, os.DirFS(r.repo.Root)); err != nil {
		t.Fatalf("copy tree: %v", err)
	}
	return &c
}

func (r *randomTree) runLive(ctx context.Context, changed, removed []string) error {
	idx := r.open(".sense")
	defer func() { _ = idx.Close() }()
	_, err := scan.RunIncremental(ctx, scan.IncrementalOptions{
		Root: r.repo.Root, Idx: idx, Matcher: r.matcher(), MaxFileSizeKB: 512,
		Output: io.Discard, Warnings: io.Discard, Changed: changed, Removed: removed,
	})
	return err
}

// unmarked reports whether the index holds no file an update left unfinished.
func (r *randomTree) unmarked() bool {
	idx := r.open(".sense")
	defer func() { _ = idx.Close() }()
	files, err := idx.FileHashMap(context.Background())
	if err != nil {
		r.t.Fatalf("read hashes: %v", err)
	}
	for _, f := range files {
		if f.Hash == "" {
			return false
		}
	}
	return true
}

// Links are written before the update finds out which types are bound to
// another base than before, and so who else must be linked again. An update that
// dies in between leaves the new links, but not the knowledge of the old ones.
func TestAnInterruptedChangeOfSuperclassIsFinished(t *testing.T) {
	useFakeEmbedder(t)
	const parcel = "class Parcel < %s::Order\nend\n"
	tree := func(t *testing.T) *randomTree {
		return randomTreeOf(t, 0, map[string]string{
			".sense/config.yml": "ignore: []\n",
			"shop/order.rb":     "module Shop\n  class Order\n    def ship\n    end\n  end\nend\n",
			"store/order.rb":    "module Store\n  class Order\n    def ship\n    end\n  end\nend\n",
			"parcel.rb":         fmt.Sprintf(parcel, "Shop"),
			"caller.rb":         "class Caller\n  def run\n    Parcel.new.ship\n  end\nend\n",
		})
	}
	base := tree(t)
	base.updateByScan()
	edit := func(r *randomTree, ctx context.Context) error {
		r.repo.Write("parcel.rb", fmt.Sprintf(parcel, "Store"))
		return r.runLive(ctx, []string{"parcel.rb"}, nil)
	}
	whole := newDyingContext(1 << 40)
	if err := edit(base.clone(t), whole); err != nil {
		t.Fatal(err)
	}
	const points = 48 // the update is in between for one point in eight
	for i := range int64(points) {
		at := whole.calls.Load() * i / points
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			t.Parallel()
			r := base.clone(t)
			_ = edit(r, newDyingContext(at)) // the last points only cost a warning
			r.updateByScan()
			if diff := diffLines(r.rebuilt(), r.dump(".sense")); len(diff) > 0 {
				t.Errorf("differs from a rebuild:\n  %s", strings.Join(diff, "\n  "))
			}
		})
	}
}
