package scan

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/embed"
	"github.com/luuuc/sense/internal/embed/embedtest"
	"github.com/luuuc/sense/internal/ignore"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

func TestNamesAreFoundHoweverTheyAreWritten(t *testing.T) {
	for _, tc := range []struct {
		name, qualified, file, text string
		want                        bool
	}{
		{"as written", "User#total", "a.rb", "user.total", true},
		{"with a question mark", "User#total?", "a.rb", "user.total?", true},
		{"inside a longer word", "total", "a.go", "subtotal()", false},
		{"association", "Order", "a.rb", "has_many :orders", true},
		{"association of two words", "Shop::LineItem", "a.rb", "has_many :line_items", true},
		{"association ending in ses", "Status", "a.rb", "has_many :statuses", true},
		{"route", "OrdersController", "routes.rb", "resources :orders", true},
		{"single route", "SessionsController", "routes.rb", "resource :session", true},
		{"stimulus controller", "UserFormController", "a.html.erb", `data-controller="user-form"`, true},
		{"stimulus controller in a folder", "Admin::UsersController", "a.html.erb", `data-controller="admin--users"`, true},
		{"hyphens up to the end of the file", "UserForm", "a.js", "user-form", true},
		{"role suffix", "WorkPackage", "a.rb", "class WorkPackagesController", true},
		{"other spelling in Go", "Order", "a.go", "orders := 1", false},
		{"unknown extension", "Order", "a.xyz", "orders", false},
		{"not at all", "Order", "a.rb", "class Invoice; end", false},
		{"only defined", "total", "a.rb", "def total\nend\ndef self.total\nend", false},
		{"accented", "Été", "a.py", "Été()", true},
		{"next to a lone underscore", "Order", "a.rb", "_, a = Order.pair", true},
		{"only an underscore", "Order", "a.rb", "_ = 1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			names := newNameSet()
			names.add(tc.qualified)
			if got := names.mentionedIn([]byte(tc.text), foldsNames(tc.file)); got != tc.want {
				t.Errorf("%q in %q = %v, want %v", tc.qualified, tc.text, got, tc.want)
			}
		})
	}
}

func TestNamelessSymbolsAreNotSearched(t *testing.T) {
	names := newNameSet()
	names.add("==")
	if len(names.exact) != 0 || foldName("s") != "s" || foldName("Controller") != "controller" {
		t.Errorf("exact = %v, fold s = %q, fold Controller = %q", names.exact, foldName("s"), foldName("Controller"))
	}
}

// relinkedBy scans before, writes after over it, and returns the untouched
// files the update chose to write again.
func relinkedBy(t *testing.T, before, after map[string]string) []string {
	t.Helper()
	dir := t.TempDir()
	for rel, text := range before {
		writeSource(t, dir, rel, text)
	}
	if _, err := Run(context.Background(), Options{Root: dir, Output: io.Discard, Warnings: io.Discard}); err != nil {
		t.Fatal(err)
	}
	adapter := openIndex(t, dir)
	t.Cleanup(func() { _ = adapter.Close() })
	h := newWalkHarness(adapter)
	h.root = dir
	t.Cleanup(h.closeParsers)
	matcher, err := ignore.Build(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.matcher = matcher
	var changed []*fileResult
	for rel, text := range after {
		writeSource(t, dir, rel, text)
		changed = append(changed, h.parseFile(dir+"/"+rel, rel))
	}
	known, err := h.preloadHashes()
	if err != nil {
		t.Fatal(err)
	}
	relinked, err := h.beginUpdate(changed, nil, known)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, fr := range relinked {
		out = append(out, fr.Rel)
	}
	slices.Sort(out)
	return out
}

func TestOnlyFilesAChangeCanAffectAreRelinked(t *testing.T) {
	ruby := map[string]string{
		"base.rb":   "class Base\n  def go\n  end\nend\n",
		"other.rb":  "class Other\n  def go\n  end\nend\n",
		"middle.rb": "class Middle < Base\nend\n",
		"leaf.rb":   "class Leaf < Middle\nend\n",
		"caller.rb": "class Caller\n  def run\n    Leaf.new.go\n  end\nend\n",
		"alone.rb":  "class Alone\n  def stay\n  end\nend\n",
	}
	goFiles := map[string]string{
		"go.mod":         "module example.com/app\n",
		"job/job.go":     "package job\n\nimport \"time\"\n\ntype Job struct{ wait time.Duration }\n",
		"clock/clock.go": "package clock\n\ntype Duration int\n",
		"run/run.go":     "package run\n\nimport \"example.com/app/job\"\n\nfunc Run() { _ = job.Job{} }\n",
	}
	rust := map[string]string{
		"src/state.rs":   "pub struct AppState {\n    pub orders: OrderRepo,\n}\n",
		"src/repo.rs":    "pub struct OrderRepo;\npub struct CartRepo;\n",
		"src/handler.rs": "fn handle(app: AppState) {\n    app.orders.insert();\n}\n",
	}
	for _, tc := range []struct {
		name          string
		before, after map[string]string
		want          []string
	}{
		{"a body", ruby, map[string]string{"base.rb": "class Base\n  def go\n    1\n  end\nend\n"}, nil},
		// Some other class is called Base too, which is not the one meant.
		{"the body of a class with a framework base",
			map[string]string{"a.rb": "class A < Framework::Base\nend\n", "b.rb": "A.new\n", "c.rb": "class Base\nend\n"},
			map[string]string{"a.rb": "class A < Framework::Base\n\nend\n"}, nil},
		// The repo has a Duration too, but this file imports another one.
		{"a field of a type from outside the repo", goFiles, map[string]string{"job/job.go": goFiles["job/job.go"] + "\n// edited\n"}, nil},
		{"a field of a type of the repo", goFiles,
			map[string]string{"job/job.go": "package job\n\nimport \"example.com/app/clock\"\n\ntype Job struct{ wait clock.Duration }\n"}, []string{"run/run.go"}},
		{"a base in the same module", map[string]string{"a.rb": "module M\n  class A\n  end\nend\n", "b.rb": "class B\n  def run\n    M::A.new.go\n  end\nend\n", "c.rb": "module M\n  class Base\n  end\nend\n"},
			map[string]string{"a.rb": "module M\n  class A < Base\n  end\nend\n"}, []string{"b.rb"}},
		{"a base written along with its class", ruby, map[string]string{"middle.rb": "class Middle < Fresh\nend\n", "fresh.rb": "class Fresh\nend\n"},
			[]string{"caller.rb", "leaf.rb"}},
		// caller.rb names neither the class that appears nor the one below it.
		{"a base that was missing",
			map[string]string{"middle.rb": "class Middle < Late\nend\n", "leaf.rb": "class Leaf < Middle\nend\n", "caller.rb": "class Caller\n  def run\n    Leaf.new.go\n  end\nend\n", "alone.rb": "class Alone\nend\n"},
			map[string]string{"late.rb": "class Late\nend\n"}, []string{"caller.rb", "leaf.rb", "middle.rb"}},
		{"a base that goes", ruby, map[string]string{"middle.rb": "class Renamed < Base\nend\n"}, []string{"caller.rb", "leaf.rb"}},
		{"a new method", ruby, map[string]string{"alone.rb": "class Alone\n  def stay\n  end\n  def go\n  end\nend\n"},
			[]string{"caller.rb"}},
		{"a new method others only define", ruby, map[string]string{"alone.rb": "class Alone\n  def stay\n  end\n  def run\n  end\nend\n"}, nil},
		// caller.rb names only the class two levels below the one that changed.
		{"a superclass", ruby, map[string]string{"middle.rb": "class Middle < Other\nend\n"}, []string{"caller.rb", "leaf.rb"}},
		{"a superclass three levels up",
			map[string]string{"a.rb": "class A\nend\n", "b.rb": "class B < A\nend\n", "c.rb": "class C < B\nend\n", "d.rb": "class D < C\nend\n",
				"base.rb": "class Base\n  def go\n  end\nend\n", "caller.rb": "class Caller\n  def run\n    D.new.go\n  end\nend\n"},
			map[string]string{"a.rb": "class A < Base\nend\n"}, []string{"b.rb", "c.rb", "caller.rb", "d.rb"}},
		{"no superclass any more", ruby, map[string]string{"middle.rb": "class Middle\nend\n"}, []string{"caller.rb", "leaf.rb"}},
		// handler.rs is found by the field, whose type decides what insert is.
		{"a field type", rust, map[string]string{"src/state.rs": "pub struct AppState {\n    pub orders: CartRepo,\n}\n"},
			[]string{"src/handler.rs"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := relinkedBy(t, tc.before, tc.after); !slices.Equal(got, tc.want) {
				t.Errorf("relinked %v, want %v", got, tc.want)
			}
		})
	}
}

var errLinking = errors.New("injected linking failure")

// faultLinkingStore fails one named call of an update's preparation.
type faultLinkingStore struct {
	*sqlite.Adapter
	fail string
}

func (f *faultLinkingStore) err(name string) error {
	if name == f.fail {
		return errLinking
	}
	return nil
}

func (f *faultLinkingStore) FileHashMap(ctx context.Context) (map[string]sqlite.CachedFile, error) {
	if err := f.err("FileHashMap"); err != nil {
		return nil, err
	}
	return f.Adapter.FileHashMap(ctx)
}

func (f *faultLinkingStore) DeclaredSymbols(ctx context.Context, ids []int64) (map[int64][]sqlite.DeclaredSymbol, error) {
	if err := f.err("DeclaredSymbols"); err != nil {
		return nil, err
	}
	return f.Adapter.DeclaredSymbols(ctx, ids)
}

func (f *faultLinkingStore) TypeLinks(ctx context.Context, ids []int64) (map[int64][]sqlite.TypeLink, error) {
	if err := f.err("TypeLinks"); err != nil {
		return nil, err
	}
	return f.Adapter.TypeLinks(ctx, ids)
}

func (f *faultLinkingStore) QualifiedNames(ctx context.Context, names []string) (map[string][]string, error) {
	if err := f.err("QualifiedNames"); err != nil {
		return nil, err
	}
	return f.Adapter.QualifiedNames(ctx, names)
}

func (f *faultLinkingStore) FilesLinkedTo(ctx context.Context, name, one, other string) ([]int64, error) {
	if err := f.err("FilesLinkedTo"); err != nil {
		return nil, err
	}
	return f.Adapter.FilesLinkedTo(ctx, name, one, other)
}

func (f *faultLinkingStore) SymbolRefs(ctx context.Context) ([]model.SymbolRef, error) {
	if err := f.err("SymbolRefs"); err != nil {
		return nil, err
	}
	return f.Adapter.SymbolRefs(ctx)
}

func (f *faultLinkingStore) EdgesOfKind(ctx context.Context, kind model.EdgeKind) ([]model.Edge, error) {
	if err := f.err("EdgesOfKind"); err != nil {
		return nil, err
	}
	return f.Adapter.EdgesOfKind(ctx, kind)
}

func (f *faultLinkingStore) MarkUnlinked(ctx context.Context, ids []int64) error {
	if err := f.err("MarkUnlinked"); err != nil {
		return err
	}
	return f.Adapter.MarkUnlinked(ctx, ids)
}

func (f *faultLinkingStore) WriteFile(ctx context.Context, file *model.File) (int64, error) {
	if err := f.err("WriteFile"); err != nil {
		return 0, err
	}
	return f.Adapter.WriteFile(ctx, file)
}

func (f *faultLinkingStore) SetFileHashes(ctx context.Context, hashes map[int64]string) error {
	if err := f.err("SetFileHashes"); err != nil {
		return err
	}
	return f.Adapter.SetFileHashes(ctx, hashes)
}

// An update that cannot work out or mark what it is about to touch must stop
// before it writes, and one that cannot finish must say so.
func TestUpdateStopsWhenItCannotTrackItsFiles(t *testing.T) {
	for _, call := range []string{"FileHashMap", "DeclaredSymbols", "TypeLinks", "QualifiedNames", "FilesLinkedTo",
		"SymbolRefs", "EdgesOfKind", "MarkUnlinked", "WriteFile", "SetFileHashes"} {
		t.Run(call, func(t *testing.T) {
			dir := t.TempDir()
			writeSource(t, dir, "base.rb", "class Base\nend\n")
			writeSource(t, dir, "sub.rb", "class Sub\nend\n")
			writeSource(t, dir, "user.rb", "Sub.new\n")
			writeSource(t, dir, "moving.rb", "class Moving\nend\n")
			if _, err := Run(context.Background(), Options{Root: dir, Output: io.Discard, Warnings: io.Discard}); err != nil {
				t.Fatal(err)
			}
			adapter := openIndex(t, dir)
			t.Cleanup(func() { _ = adapter.Close() })
			h := newWalkHarness(&faultLinkingStore{adapter, call})
			h.root = dir
			t.Cleanup(h.closeParsers)
			writeSource(t, dir, "sub.rb", "class Sub < Base\nend\n")
			writeSource(t, dir, "new.rb", "class New\nend\nclass Moving\nend\n")
			err := h.processFiles(dir, []string{"new.rb", "sub.rb"}, []string{"moving.rb"})
			if err == nil {
				err = h.finishUpdate()
			}
			if !errors.Is(err, errLinking) {
				t.Errorf("err = %v, want the injected one", err)
			}
		})
	}
}

// failsLaterStore answers SymbolRefs once, then fails.
type failsLaterStore struct {
	*sqlite.Adapter
	asked bool
}

func (f *failsLaterStore) SymbolRefs(ctx context.Context) ([]model.SymbolRef, error) {
	if f.asked {
		return nil, errLinking
	}
	f.asked = true
	return f.Adapter.SymbolRefs(ctx)
}

// When a missing base appears, the index holds no link to it yet, so the types
// below it are looked up a second time, from the text of the files naming it. If
// that fails, so must the update, or files that use them keep their old links.
func TestUpdateStopsWhenItCannotFindTheSubclassesOfANewBase(t *testing.T) {
	dir := t.TempDir()
	writeSource(t, dir, "sub.rb", "class Sub < Base\nend\n")
	writeSource(t, dir, "user.rb", "Sub.new.ship\n")
	if _, err := Run(context.Background(), Options{Root: dir, Output: io.Discard, Warnings: io.Discard}); err != nil {
		t.Fatal(err)
	}
	adapter := openIndex(t, dir)
	t.Cleanup(func() { _ = adapter.Close() })
	h := newWalkHarness(&failsLaterStore{Adapter: adapter})
	h.root = dir
	t.Cleanup(h.closeParsers)
	writeSource(t, dir, "base.rb", "class Base\n  def ship\n  end\nend\n")
	if err := h.processFiles(dir, []string{"base.rb"}, nil); !errors.Is(err, errLinking) {
		t.Errorf("err = %v, want the injected one", err)
	}
}

// A class that moves keeps its name, so only the files linked to it, or to a
// same-named method it now comes before, can change. The word itself is common.
func TestMovingAClassRelinksOnlyTheFilesLinkedToIt(t *testing.T) {
	dir := t.TempDir()
	call := func(class, receiver string) string {
		return "class " + class + "\n  def run(x)\n    " + receiver + ".title\n  end\nend\n"
	}
	for rel, text := range map[string]string{
		"m/base.rb":  "class Base\nend\n",
		"m/post.rb":  "class Post < Base\n  def title\n  end\nend\n",
		"c/early.rb": "class Early\n  def title\n  end\nend\n",
		"one.rb":     call("One", "Post.new"),
		"two.rb":     call("Two", "x"), // binds to the first title, Early's
		"three.rb":   "class Three\n  def title\n  end\nend\n",
	} {
		writeSource(t, dir, rel, text)
	}
	if _, err := Run(context.Background(), Options{Root: dir, Output: io.Discard, Warnings: io.Discard}); err != nil {
		t.Fatal(err)
	}
	adapter := openIndex(t, dir)
	t.Cleanup(func() { _ = adapter.Close() })
	for _, tc := range []struct {
		to   string
		want []string
	}{
		{"n/post.rb", []string{"one.rb"}},
		{"a/post.rb", []string{"one.rb", "two.rb"}},
	} {
		h := newWalkHarness(adapter)
		h.root = dir
		t.Cleanup(h.closeParsers)
		writeSource(t, dir, tc.to, "class Post < Base\n  def title\n  end\nend\n")
		known, err := h.preloadHashes()
		if err != nil {
			t.Fatal(err)
		}
		touched := map[string]bool{tc.to: true, "m/post.rb": true}
		relinked, err := h.filesToRelink([]*fileResult{h.parseFile(dir+"/"+tc.to, tc.to)}, []string{"m/post.rb"}, touched, known)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, fr := range relinked {
			got = append(got, fr.Rel)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("moving to %s relinks %v, want %v", tc.to, got, tc.want)
		}
	}
}

func (f *faultLinkingStore) FilesWithNewOutsideLinks(ctx context.Context) ([]int64, error) {
	if err := f.err("FilesWithNewOutsideLinks"); err != nil {
		return nil, err
	}
	return f.Adapter.FilesWithNewOutsideLinks(ctx)
}

func (f *faultLinkingStore) EmbeddedTexts(ctx context.Context, ids []int64) (map[int64]string, error) {
	if err := f.err("EmbeddedTexts"); err != nil {
		return nil, err
	}
	return f.Adapter.EmbeddedTexts(ctx, ids)
}

func (f *faultLinkingStore) SymbolsForFiles(ctx context.Context, ids []int64) ([]sqlite.EmbedSymbol, error) {
	if err := f.err("SymbolsForFiles"); err != nil {
		return nil, err
	}
	return f.Adapter.SymbolsForFiles(ctx, ids)
}

func (f *faultLinkingStore) DeleteEmbeddings(ctx context.Context, ids []int64) error {
	if err := f.err("DeleteEmbeddings"); err != nil {
		return err
	}
	return f.Adapter.DeleteEmbeddings(ctx, ids)
}

func (f *faultLinkingStore) OutsideLinks(ctx context.Context) (map[int64]int64, error) {
	if err := f.err("OutsideLinks"); err != nil {
		return nil, err
	}
	return f.Adapter.OutsideLinks(ctx)
}

func (f *faultLinkingStore) PrepareEmbeddingTextStmt(ctx context.Context) (*sql.Stmt, error) {
	if err := f.err("PrepareEmbeddingTextStmt"); err != nil {
		return nil, err
	}
	return f.Adapter.PrepareEmbeddingTextStmt(ctx)
}

// An embedding must not outlive its text unnoticed: when the outdated ones
// cannot be found or dropped, the update fails and its files stay unfinished.
// Likewise no embedding is stored without a record of its text.
func TestOutdatedEmbeddingsAreNeverKeptSilently(t *testing.T) {
	ctx := context.Background()
	for call, step := range map[string]func(*harness) error{
		"FilesWithNewOutsideLinks": (*harness).dropOutdatedEmbeddings,
		"EmbeddedTexts":            (*harness).dropOutdatedEmbeddings,
		"SymbolsForFiles":          (*harness).dropOutdatedEmbeddings,
		"DeleteEmbeddings":         (*harness).dropOutdatedEmbeddings,
		"OutsideLinks":             (*harness).embedSymbols,
		"PrepareEmbeddingTextStmt": (*harness).embedSymbols,
	} {
		t.Run(call, func(t *testing.T) {
			adapter := newOpenAdapter(t)
			file, err := adapter.WriteFile(ctx, &model.File{Path: "a.rb", Language: "ruby"})
			if err != nil {
				t.Fatal(err)
			}
			for i, name := range []string{"Embedded", "Pending"} {
				id, err := adapter.WriteSymbol(ctx, &model.Symbol{FileID: file, Name: name, Qualified: name, Kind: model.KindClass, LineStart: i + 1, LineEnd: i + 1})
				if err != nil {
					t.Fatal(err)
				}
				if name == "Embedded" {
					if err := adapter.WriteEmbedding(ctx, id, []byte{0}); err != nil {
						t.Fatal(err)
					}
				}
			}
			h := newWalkHarness(&faultLinkingStore{adapter, call})
			h.root = t.TempDir()
			h.changedFileIDs = []int64{file}
			h.newEmbedder = func(int) (embed.Embedder, error) { return embedtest.NewFakeEmbedder(embed.Dimensions), nil }
			if err := step(h); !errors.Is(err, errLinking) {
				t.Errorf("error = %v, want %v", err, errLinking)
			}
		})
	}
}
