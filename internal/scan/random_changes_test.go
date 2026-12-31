package scan_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/luuuc/sense/internal/config"
	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/freshen"
	"github.com/luuuc/sense/internal/ignore"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/scan/scantest"
	"github.com/luuuc/sense/internal/sqlite"
)

// An updated index must equal the one a rebuild of the same tree gives. The
// test edits a small multi-language tree at random, brings the index up to date
// after each round, and compares it with a rebuild. Seeds are fixed, so a
// failure repeats.
//
// Left out: temporal links, which only a full scan computes, and rounds that
// hold a file with a syntax error, whose old symbols are kept on purpose until
// it parses again.
const (
	randomRounds      = 10
	randomOpsPerRound = 4
	randomSeeds       = 8
	// randomMoreLanguages is how many of the seeds, the last ones, start from
	// newMoreLanguagesTree.
	randomMoreLanguages = 2
)

func TestRandomChangesMatchARebuild(t *testing.T) {
	useFakeEmbedder(t)
	updates := map[string]func(*randomTree){
		"scan":     (*randomTree).updateByScan,
		"live":     (*randomTree).updateLive,
		"session":  (*randomTree).updateBySession,
		"terminal": (*randomTree).updateByNewCheck,
	}
	if !testing.Short() { // builds the binary
		sense := buildSense(t)
		updates["one server"] = func(r *randomTree) { r.updateByServers(sense, 1) }
		updates["two servers"] = func(r *randomTree) { r.updateByServers(sense, 2) }
	}
	for name, update := range updates {
		for seed := range uint64(randomSeeds) {
			t.Run(fmt.Sprintf("%s/%d", name, seed), func(t *testing.T) {
				t.Parallel() // the runs only read the embedder swapped above
				newTree := newRandomTree
				if seed >= randomSeeds-randomMoreLanguages {
					newTree = newMoreLanguagesTree
				}
				tree := newTree(t, seed)
				update(tree)
				for round := range randomRounds {
					tree.round = round
					ops := tree.changeWhileAsked()
					update(tree)
					if tree.broken != "" {
						continue
					}
					if diff := diffLines(tree.rebuilt(), tree.dump(".sense")); len(diff) > 0 {
						t.Errorf("round %d (%s) differs from a rebuild:\n  %s",
							round, strings.Join(ops, ", "), strings.Join(diff[:min(len(diff), 40)], "\n  "))
					}
				}
			})
		}
	}
}

// Known exception: a new path alias in tsconfig.json links files whose own text
// did not change, and neither update reads them again. Only a rebuild does.
func TestTSConfigPathsNeedARebuild(t *testing.T) {
	useFakeEmbedder(t)
	tree := newRandomTree(t, 0)
	tree.repo.Write("src/alias.ts", "import { fetchAll as get } from '@lib/http'\n\nexport function viaAlias() {\n  return get()\n}\n")
	tree.updateByScan()
	tree.repo.Write("tsconfig.json", `{"compilerOptions": {"baseUrl": ".", "paths": {"@lib/*": ["src/*"]}}}`)
	tree.updateByScan()
	missing := "missing link calls src/alias.ts viaAlias -> src/http.ts fetchAll line 4 confidence 1.0"
	if !slices.Contains(diffLines(tree.rebuilt(), tree.dump(".sense")), missing) {
		t.Error("the updated index has the aliased link: this exception is gone, delete the test")
	}
}

// randomTree is a working tree under random edits, and its index.
type randomTree struct {
	t      *testing.T
	repo   *scantest.Repo
	rng    *rand.Rand
	step   int
	broken string            // the file holding a syntax error, if any
	seen   map[string]string // the live update's last view: path to content
	check  *freshen.Checker  // the session's, once it started
	asked  []*client.Client  // the servers' sessions, once they started
	said   []*serverLog      // what each server wrote to stderr
	round  int               // of the test, for a failure to name
}

// serverLog keeps what a server writes to stderr, where it says why a check of
// the index was turned away.
type serverLog struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *serverLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *serverLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func newRandomTree(t *testing.T, seed uint64) *randomTree {
	files := map[string]string{
		// Present from the start, so no scan is a first run that sets up AI tools.
		".sense/config.yml":  "ignore: []\n",
		".gitignore":         "*.log\n",
		"go.mod":             "module example.com/app\n\ngo 1.24\n",
		"go/store/store.go":  "package store\n\ntype Store interface {\n\tGet(id int) string\n\tPut(id int, v string)\n}\n\nfunc Open() string { return \"\" }\n",
		"go/mem/mem.go":      "package mem\n\ntype Mem struct{}\n\nfunc (m *Mem) Get(id int) string { return \"\" }\n\nfunc (m *Mem) Put(id int, v string) {}\n\nfunc New() *Mem { return &Mem{} }\n",
		"go/mem/mem_test.go": "package mem\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) { New() }\n",
		"go/disk/disk.go":    "package disk\n\ntype Disk struct{}\n\nfunc (d Disk) Get(id int) string { return \"\" }\n\nfunc New() *Disk { return &Disk{} }\n",
		"go/api/api.go":      "package api\n\nimport (\n\t\"example.com/app/go/disk\"\n\t\"example.com/app/go/mem\"\n\t\"example.com/app/go/store\"\n)\n\ntype API struct{ s store.Store }\n\nfunc Serve() {\n\tstore.Open()\n\tmem.New()\n\tdisk.New()\n}\n",

		"app/models/application_record.rb": "class ApplicationRecord\nend\n",
		"app/models/user.rb":               "class User < ApplicationRecord\n  has_many :orders\n\n  def total\n    orders.sum\n  end\nend\n",
		"app/models/order.rb":              "class Order < ApplicationRecord\n  belongs_to :user\n  has_many :line_items\n\n  def close\n    Billing.new.call\n  end\nend\n",
		"app/models/line_item.rb":          "class LineItem < ApplicationRecord\n  belongs_to :order\nend\n",
		"app/services/billing.rb":          "class Billing\n  def call\n    Order.new.close\n  end\nend\n",
		"spec/models/user_spec.rb":         "class UserSpec\n  def check\n    User.new.total\n  end\nend\n",
		"spec/models/order_spec.rb":        "class OrderSpec\n  def check\n    Order.new.close\n  end\nend\n",

		// Links the text does not spell out: by inheritance, route and suffix.
		"app/models/admin_user.rb":             "class AdminUser < User\nend\n",
		"app/services/report.rb":               "class Report\n  def call\n    AdminUser.new.total\n  end\nend\n",
		"app/controllers/orders_controller.rb": "class OrdersController\n  def index\n  end\nend\n",
		"app/serializers/order_serializer.rb":  "class OrderSerializer\nend\n",
		"config/routes.rb":                     "Rails.application.routes.draw do\n  resources :orders\nend\n",

		// Links to a method the text does not call by name.
		"app/workers/mail_worker.rb":      "class MailWorker\n  def perform(id)\n  end\nend\n",
		"app/services/notifier.rb":        "class Notifier\n  def call\n    MailWorker.perform_async(1)\n  end\nend\n",
		"app/services/monthly_billing.rb": "class MonthlyBilling < Billing\n  def call\n    super\n  end\nend\n",

		// Two classes called Order, a superclass written by its short name, and
		// one class opened twice with different superclasses.
		"app/models/shop/order.rb":       "module Shop\n  class Order\n    def ship\n      weigh\n    end\n\n    def weigh\n    end\n  end\nend\n",
		"app/models/shop/crate.rb":       "module Shop\n  class Crate\n    def ship\n    end\n  end\nend\n",
		"app/models/shop/rush.rb":        "module Shop\n  class Rush < Crate\n  end\nend\n",
		"app/services/courier.rb":        "class Courier\n  def call\n    Shop::Rush.new.ship\n    Parcel.new.close\n    Parcel.new.ship\n  end\nend\n",
		"lib/parcel.rb":                  "class Parcel < Shop::Order\nend\n",
		"lib/parcel_patch.rb":            "class Parcel < Order\nend\n",
		"app/services/orders_service.rb": "class OrdersService\nend\n",

		// Five types deep: the outermost has Get and Put only through the last.
		"go/deep/deep.go": "package deep\n\ntype E struct{}\n\nfunc (E) Get(id int) string { return \"\" }\n\nfunc (E) Put(id int, v string) {}\n\ntype D struct{ E }\n\ntype C struct{ D }\n\ntype B struct{ C }\n\ntype A struct{ B }\n",

		// The macro ties each model that calls it to Attachment.
		"lib/acts_as_attachable.rb": "module Attachable\n  def acts_as_attachable\n    Attachment.table_name\n  end\nend\n",
		"app/models/attachment.rb":  "class Attachment < ApplicationRecord\nend\n",
		"app/models/message.rb":     "class Message < ApplicationRecord\n  acts_as_attachable\nend\n",

		"src/user.test.ts": "import { load } from './user'\n\nexport function checkUser() {\n  return load()\n}\n",
		"src/user.ts":      "import { fetchAll } from './http'\n\nexport function load() {\n  return fetchAll()\n}\n",
		"src/http.ts":      "export function fetchAll() {\n  return 1\n}\n",
		"src/page.ts":      "import { load } from './user'\n\nexport class Page {\n  render() {\n    return load()\n  }\n}\n",
	}
	for i := range 5 {
		next := (i + 1) % 5
		files[fmt.Sprintf("py/m%d.py", i)] = fmt.Sprintf(
			"from py.m%d import f%d\n\n\ndef f%d():\n    return f%d()\n\n\nclass C%d:\n    def go(self):\n        return f%d()\n",
			next, next, i, next, i, i)
	}
	files["py/test_m0.py"] = "from py.m0 import f0\n\n\ndef test_f0():\n    return f0()\n"
	return randomTreeOf(t, seed, files)
}

func randomTreeOf(t *testing.T, seed uint64, files map[string]string) *randomTree {
	return &randomTree{
		t:    t,
		repo: scantest.NewRepo(t, files),
		rng:  rand.New(rand.NewPCG(seed, 34)),
		seen: map[string]string{},
	}
}

// newMoreLanguagesTree is a tree in the languages newRandomTree lacks. Several
// find a name through the file's imports or package, not by the name alone. In
// each, one file holds a type, one builds on it and one calls it through both.
func newMoreLanguagesTree(t *testing.T, seed uint64) *randomTree {
	return randomTreeOf(t, seed, map[string]string{
		".sense/config.yml": "ignore: []\n",
		".gitignore":        "*.log\n",

		"cs/data/Repo.cs":    "namespace Data {\n  public interface IRepo { int Get(); }\n  public class Repo : IRepo { public int Get() { return 1; } }\n}\n",
		"cs/app/Service.cs":  "using Data;\nnamespace App {\n  public class Service : Repo {\n    private readonly IRepo _repo;\n    public int Go() { return _repo.Get(); }\n  }\n}\n",
		"cs/app/Program.cs":  "using App;\nnamespace Main {\n  public class Program {\n    private readonly Service _service;\n    public int Run() { return _service.Go() + _service.Get(); }\n  }\n}\n",
		"cs/other/Repo.cs":   "namespace Other {\n  public class Repo { public int Get() { return 2; } }\n}\n",
		"kt/data/Repo.kt":    "package data\n\nopen class Repo {\n  fun get(): Int {\n    return 1\n  }\n}\n",
		"kt/app/Service.kt":  "package app\n\nimport data.Repo\n\nclass Service : Repo() {\n  fun go(): Int {\n    return get()\n  }\n}\n",
		"kt/app/Main.kt":     "package app\n\nimport data.*\n\nclass Main(val service: Service) {\n  fun run(): Int {\n    return service.get() + Repo().get()\n  }\n}\n",
		"swift/Order.swift":  "public struct Order: Codable {\n  public var total: Int\n  public func close() -> Int { return total }\n}\n",
		"swift/Reopen.swift": "extension Order {\n  public func reopen() { _ = close() }\n}\n",
		"swift/Base.swift":   "class BaseScreen {\n  func refresh() {}\n}\n",
		"swift/Screen.swift": "class Screen: BaseScreen {\n  var order: Order\n  func show() { order.reopen(); refresh() }\n}\n",
		"rs/lib.rs":          "pub mod repo;\npub mod state;\nuse crate::repo::Repo;\npub fn run() { Repo::new().save(); }\n",
		"rs/repo.rs":         "pub struct Repo;\npub trait Save { fn save(&self); }\nimpl Repo { pub fn new() -> Repo { Repo } }\nimpl Save for Repo { fn save(&self) {} }\n",
		"rs/state.rs":        "use crate::repo::Repo;\npub struct State { pub repo: Repo }\npub fn handle(s: State) { s.repo.save(); }\n",
		"java/Base.java":     "package shop;\npublic class Base {\n  int save() { return 1; }\n}\n",
		"java/Parcel.java":   "package shop;\npublic class Parcel extends Base {\n  Line line;\n  int go() { return new Line().run(); }\n}\n",
		"java/Crate.java":    "package shop;\npublic class Crate extends Parcel {\n  int send() { return line.run() + new Depot().line().run(); }\n}\n",
		"java/Depot.java":    "package shop;\npublic class Depot extends Base {\n  Parcel parcel() { return null; }\n  Line line() { return parcel().line; }\n  int ship() { return parcel().save(); }\n}\n",
		// Shelf reaches Kept's method and nested class through what Held extends.
		"java/Kept.java":  "package shop;\npublic interface Kept {\n  int keep();\n  class Tag {\n    int print() { return 3; }\n  }\n}\n",
		"java/Held.java":  "package shop;\npublic interface Held extends Kept, Store<Line> {\n  int hold();\n}\n",
		"java/Shelf.java": "package shop;\npublic abstract class Shelf implements Held {\n  Tag tag;\n  java.util.List<Line> lines;\n  int stock(Held h) { return h.keep() + new Tag().print() + tag.print(); }\n}\n",
		// A second Line, in another package: imports say which one is meant.
		"java/draw/Line.java": "package shop.draw;\npublic class Line extends Pen {\n  public int run() { return 2; }\n}\n",
		"java/draw/Pen.java":  "package shop.draw;\npublic class Pen {\n  public Line next() { return null; }\n}\n",
		"java/Sketch.java":    "package shop;\nimport shop.draw.Line;\npublic class Sketch {\n  Line line;\n  int go() { return line.next().run(); }\n}\n",
		"java/part/Line.java": "package shop.part;\npublic class Line {\n  public int run() { return new Parcel().save(); }\n}\n",
		"php/Model.php":       "<?php\nnamespace App\\Models;\nabstract class Model {\n  public function save() { return true; }\n}\n",
		"php/User.php":        "<?php\nnamespace App\\Models;\nclass User extends Model {\n  public function orders() { return $this->hasMany(Order::class); }\n}\n",
		"php/Order.php":       "<?php\nnamespace App\\Models;\nclass Order extends Model {\n}\n",
		"php/Signup.php":      "<?php\nnamespace App\\Services;\nuse App\\Models\\User;\nclass Signup {\n  public function run() { $u = new User(); $u->save(); return $u->orders(); }\n}\n",
		"php/SendMail.php":    "<?php\nnamespace App\\Jobs;\nclass SendMail {\n  public function handle() { return 1; }\n}\n",
		"php/Checkout.php":    "<?php\nnamespace App\\Services;\nuse App\\Jobs\\SendMail;\nclass Checkout {\n  public function run() { SendMail::dispatch(); }\n}\n",
		// A template finds its members through the class beside it, and through what
		// that one extends: an abstract Pay, and not the Pay that implements it.
		"ng/cart.component.html":  "<app-row (picked)=\"save()\"></app-row>\n<b (click)=\"reload()\">{{ total }}</b>\n",
		"ng/cart.component.ts":    "import { Component, inject } from '@angular/core'\nimport { Pay } from './pay'\nimport { ListComponent } from './list.component'\n\n@Component({ selector: 'app-cart', templateUrl: './cart.component.html' })\nexport class CartComponent extends ListComponent {\n  private pay = inject(Pay)\n  total = this.pay.sum(1)\n  save() {}\n}\n",
		"ng/list.component.ts":    "import { Component } from '@angular/core'\n\nexport class ListComponent {\n  reload() {}\n}\n",
		"ng/row.component.ts":     "import { Component } from '@angular/core'\n\n@Component({ selector: 'app-row' })\nexport class RowComponent {}\n",
		"ng/old/row.component.ts": "import { Component } from '@angular/core'\n\n@Component({ selector: 'app-row' })\nexport class OldRowComponent {}\n",
		"ng/sums.ts":              "export abstract class Sums {\n  abstract sum(n: number): number\n}\n",
		"ng/pay.ts":               "import { Sums } from './sums'\n\nexport abstract class Pay extends Sums {}\n",
		"ng/real/pay.ts":          "import { Pay as Base } from '../pay'\n\nexport class Pay extends Base {\n  sum(n: number) { return n }\n}\n",
		// Dart follows a call through the types of several files, and sees a name
		// through what the imported files export.
		"dart/lib/box.dart":       "class Box<T> {\n  T item;\n  T open() => item;\n  void shut() {}\n}\n",
		"dart/lib/coin.dart":      "import 'base.dart';\n\nclass Coin extends Base {\n  int spend() {\n    return save();\n  }\n}\n",
		"dart/lib/base.dart":      "part 'base_part.dart';\n\nclass Base {\n  int save() {\n    return keep();\n  }\n}\n",
		"dart/lib/base_part.dart": "part of 'base.dart';\n\nint keep() => 1;\n\nextension Kept on Base {\n  int again() => save();\n}\n",
		"dart/lib/all.dart":       "export 'box.dart';\nexport 'coin.dart';\n",
		"dart/lib/wallet.dart":    "import 'all.dart';\n\nclass Wallet extends Box<Coin> {\n  final Box<Coin> spare;\n  int pay() {\n    return open().spend();\n  }\n}\n",
		"dart/lib/app.dart":       "import 'wallet.dart';\nimport 'base.dart' as b;\n\nclass App {\n  final Wallet wallet;\n  int run() {\n    wallet.spare.open().save();\n    b.keep();\n    return wallet.item.again();\n  }\n}\n",
		// Elixir reads a name with what other files say: the imports of the
		// module, the view of a template, the module a config key names.
		"ex/config/config.exs":                     "import Config\nconfig :shop, :repo, Shop.Live\n",
		"ex/config/prod.exs":                       "import Config\nconfig :shop, :repo, Shop.Other\n",
		"ex/lib/shop/other.ex":                     "defmodule Shop.Other do\n  def all, do: []\nend\n",
		"ex/lib/shop/priced.ex":                    "defprotocol Shop.Priced do\n  def price(x)\nend\ndefimpl Shop.Priced, for: Shop.Live do\n  def price(x), do: x\nend\ndefimpl Shop.Priced, for: Shop.Other do\n  def price(x), do: x\nend\n",
		"ex/lib/shop/live.ex":                      "defmodule Shop.Live do\n  def all, do: []\nend\n",
		"ex/lib/shop/orders.ex":                    "defmodule Shop.Orders do\n  import Shop.Money\n  def all, do: Application.get_env(:shop, :repo).all()\n  def total(o), do: cents(o)\nend\n",
		"ex/lib/shop/money.ex":                     "defmodule Shop.Money do\n  def cents(x), do: x\nend\n",
		"ex/lib/web/views/order_view.ex":           "defmodule Web.OrderView do\n  alias Shop.Orders\n  def line(o), do: render(\"show.html\", o: o)\nend\n",
		"ex/lib/web/templates/order/show.html.eex": "<%= Orders.total(@o) %>\n<%= line(@o) %>\n",
		"ex/lib/web/page_controller.ex":            "defmodule Web.PageController do\n  def home(conn, _), do: render(conn, :home)\nend\n",
		"ex/lib/web/page_html.ex":                  "defmodule Web.PageHTML do\n  embed_templates \"page_html/*\"\nend\n",
		"ex/lib/web/page_html/home.html.heex":      "<p>{Shop.Orders.all()}</p>\n",
		"web/hook.ts":                              "export function useThing() {\n  return 1\n}\n",
		"web/button.tsx":                           "import { useThing } from './hook'\n\nexport function Button() {\n  return useThing()\n}\n",
		"web/old.js":                               "import { useThing } from './hook'\n\nexport function legacy() {\n  return useThing()\n}\n",
	})
}

// updateByScan is a plain `sense scan`, then the background embedder.
func (r *randomTree) updateByScan() {
	r.repo.Scan(scan.Options{EmbeddingsEnabled: true})
	r.embedPending()
}

// updateLive hands the changed and removed files straight to the live-update
// code, then runs the background embedder.
func (r *randomTree) updateLive() {
	if len(r.seen) == 0 {
		r.updateByScan()
		r.seen = r.indexable()
		return
	}
	now := r.indexable()
	changed, removed := changesBetween(r.seen, now)
	r.seen = now

	if err := r.runLive(context.Background(), changed, removed); err != nil {
		r.t.Fatalf("live update: %v", err)
	}
	r.embedPending()
}

// updateBySession lets the check of one long session find what changed. Its
// first check meets an index that no check has seen before.
func (r *randomTree) updateBySession() {
	if r.check == nil {
		r.updateByScan()
		idx := r.open(".sense")
		r.t.Cleanup(func() { _ = idx.Close() })
		r.check = freshen.NewChecker(r.repo.Root, idx)
	}
	r.runCheck(r.check)
}

// updateByNewCheck is updateBySession with a new process every time, so what
// the tree looked like comes from the index.
func (r *randomTree) updateByNewCheck() {
	if r.step == 0 {
		r.updateByScan()
	}
	idx := r.open(".sense")
	defer func() { _ = idx.Close() }()
	r.runCheck(freshen.NewChecker(r.repo.Root, idx))
}

func (r *randomTree) runCheck(c *freshen.Checker) {
	if _, err := c.Check(context.Background()); err != nil {
		r.t.Fatalf("check: %v", err)
	}
	r.embedPending()
}

func buildSense(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "sense")
	build := exec.Command("go", "build", "-o", bin, "./cmd/sense")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// updateByServers asks a question of n `sense mcp` processes at once. They have
// nothing but the question to tell them that files changed.
func (r *randomTree) updateByServers(bin string, n int) {
	if len(r.asked) == 0 {
		r.updateByScan()
		for range n {
			r.asked = append(r.asked, r.startServer(bin))
		}
	}
	r.ask()
	r.embedPending()
}

func (r *randomTree) startServer(bin string) *client.Client {
	c, err := client.NewStdioMCPClient(bin, append(os.Environ(), "SENSE_EMBEDDINGS=false"), "mcp", "--dir", r.repo.Root)
	if err != nil {
		r.t.Fatalf("start sense mcp: %v", err)
	}
	r.t.Cleanup(func() { _ = c.Close() })
	said := &serverLog{}
	if stderr, ok := client.GetStderr(c); ok {
		go func() { _, _ = io.Copy(said, stderr) }()
	}
	r.said = append(r.said, said)
	hello := mcp.InitializeRequest{}
	hello.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	hello.Params.ClientInfo = mcp.Implementation{Name: "test", Version: "1"}
	if _, err := c.Initialize(context.Background(), hello); err != nil {
		r.t.Fatalf("initialize: %v", err)
	}
	return c
}

// ask puts the same question to every session at once.
func (r *randomTree) ask() {
	var wg sync.WaitGroup
	for i, c := range r.asked {
		wg.Go(func() {
			req := mcp.CallToolRequest{}
			req.Params.Name = "sense_status"
			res, err := c.CallTool(context.Background(), req)
			if err != nil || res.IsError || len(res.Content) != 1 {
				r.t.Errorf("round %d, server %d: sense_status: %+v, %v, want an answer without a note\nits stderr:\n%s",
					r.round, i, res, err, r.said[i])
			}
		})
	}
	wg.Wait()
}

// changeWhileAsked is change, with questions coming in meanwhile when there are
// sessions to ask.
func (r *randomTree) changeWhileAsked() []string {
	done := make(chan struct{})
	go func() { defer close(done); r.ask() }()
	ops := r.change()
	<-done
	return ops
}

// changesBetween lists the files that differ and the ones that are gone.
func changesBetween(before, after map[string]string) (changed, removed []string) {
	for rel, text := range after {
		if old, ok := before[rel]; !ok || old != text {
			changed = append(changed, rel)
		}
	}
	for rel := range before {
		if _, ok := after[rel]; !ok {
			removed = append(removed, rel)
		}
	}
	sort.Strings(changed)
	sort.Strings(removed)
	return changed, removed
}

func (r *randomTree) embedPending() {
	idx := r.open(".sense")
	defer func() { _ = idx.Close() }()
	if _, err := scan.EmbedPending(context.Background(), idx, r.repo.Root); err != nil {
		r.t.Fatalf("embed pending: %v", err)
	}
}

func (r *randomTree) matcher() *ignore.Matcher {
	cfg, err := config.Load(r.repo.Root)
	if err != nil {
		r.t.Fatalf("load config: %v", err)
	}
	m, err := ignore.Build(r.repo.Root, cfg.Ignore)
	if err != nil {
		r.t.Fatalf("build matcher: %v", err)
	}
	return m
}

func (r *randomTree) open(senseDir string) *sqlite.Adapter {
	idx, err := sqlite.Open(context.Background(), filepath.Join(r.repo.Root, senseDir, "index.db"))
	if err != nil {
		r.t.Fatalf("open index: %v", err)
	}
	return idx
}

// indexable maps every source file the scan would index to its content.
func (r *randomTree) indexable() map[string]string {
	return r.sources(r.matcher())
}

// sources maps source files to their content, skipping what m ignores.
func (r *randomTree) sources(m *ignore.Matcher) map[string]string {
	out := map[string]string{}
	err := filepath.WalkDir(r.repo.Root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == r.repo.Root {
			return err
		}
		rel, _ := filepath.Rel(r.repo.Root, path)
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") || m != nil && m.Match(rel, true) {
				return fs.SkipDir
			}
			return nil
		}
		if extract.ForFile(rel) == nil || m != nil && m.Match(rel, false) {
			return nil
		}
		text, err := os.ReadFile(path)
		out[rel] = string(text)
		return err
	})
	if err != nil {
		r.t.Fatalf("walk tree: %v", err)
	}
	return out
}

// randomOps is what can happen to a tree. An entry listed twice is twice as
// likely.
var randomOps = map[string]func(*randomTree, string){
	"append": func(r *randomTree, f string) { r.repo.Write(f, r.read(f)+r.snippet(f)) },
	"body": func(r *randomTree, f string) {
		r.repo.Write(f, strings.Replace(r.read(f), "return ", "return  ", 1)+"\n")
	},
	"delete":   func(r *randomTree, f string) { r.remove(f) },
	"create":   (*randomTree).create,
	"nest":     (*randomTree).nest,
	"mvdir":    (*randomTree).moveDir,
	"rename":   (*randomTree).rename,
	"replace":  (*randomTree).replace,
	"renamefn": (*randomTree).renameFunction,
	"comeback": (*randomTree).renameUnwritten,
	"ignore": func(r *randomTree, f string) {
		r.repo.Write(".gitignore", r.read(".gitignore")+"/"+filepath.Dir(f)+"/\n")
	},
	"unignore": func(r *randomTree, _ string) { r.repo.Write(".gitignore", "*.log\n") },
	"unlink":   (*randomTree).unlink,
	"config":   (*randomTree).toggleConfigIgnore,
	"touch":    func(r *randomTree, _ string) { r.appendToMany("\n") },
	"break":    (*randomTree).breakSyntax,
}

// change applies one round of random edits and returns their names. A file
// broken last round is repaired first.
func (r *randomTree) change() []string {
	r.mend()
	names := make([]string, 0, len(randomOps)+1)
	for name := range randomOps {
		names = append(names, name)
	}
	names = append(names, "append", "comeback")
	sort.Strings(names)

	var done []string
	for range randomOpsPerRound {
		r.step++
		name := names[r.rng.IntN(len(names))]
		file := r.pick(r.files())
		if file == r.broken && file != "" {
			continue
		}
		randomOps[name](r, file)
		done = append(done, name+" "+file)
		if r.broken != "" {
			break
		}
	}
	return done
}

// mend repairs the file breakSyntax broke, if any.
func (r *randomTree) mend() {
	if r.broken != "" {
		r.repo.Write(r.broken, strings.TrimSuffix(r.read(r.broken), brokenTail))
		r.broken = ""
	}
}

func (r *randomTree) pick(from []string) string { return from[r.rng.IntN(len(from))] }

func (r *randomTree) files() []string {
	var names []string
	for rel := range r.sources(nil) {
		names = append(names, rel)
	}
	sort.Strings(names)
	return names
}

func (r *randomTree) read(rel string) string {
	text, err := os.ReadFile(filepath.Join(r.repo.Root, rel))
	if err != nil {
		r.t.Fatalf("read %s: %v", rel, err)
	}
	return string(text)
}

func (r *randomTree) remove(rel string) {
	if err := os.Remove(filepath.Join(r.repo.Root, rel)); err != nil {
		r.t.Fatalf("remove %s: %v", rel, err)
	}
}

func (r *randomTree) move(from, to string) {
	to = filepath.Join(r.repo.Root, to)
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		r.t.Fatalf("mkdir for %s: %v", to, err)
	}
	if err := os.Rename(filepath.Join(r.repo.Root, from), to); err != nil {
		r.t.Fatalf("move %s: %v", from, err)
	}
}

// snippet is new code in the language of file. The names come from a small
// pool, so files often define the same one and call each other's.
func (r *randomTree) snippet(file string) string {
	k, callee := r.rng.IntN(6), r.rng.IntN(6)
	switch filepath.Ext(file) {
	case ".go":
		return fmt.Sprintf("\nfunc Zed%d() { Zed%d() }\n", k, callee)
	case ".py":
		return fmt.Sprintf("\n\ndef zed%d():\n    return zed%d()\n", k, callee)
	case ".rb":
		return fmt.Sprintf("\nclass Zed%d\n  has_many :zed%ds\n\n  def call\n    Zed%d.new.call\n  end\nend\n", k, callee, callee)
	case ".cs":
		return fmt.Sprintf("\nnamespace Z%d {\n  public class Zed%d {\n    public int Run() { return new Zed%d().Run(); }\n  }\n}\n", k%2, k, callee)
	case ".kt":
		return fmt.Sprintf("\nopen class Zed%d : Zed%d() {\n  fun run%d(): Int {\n    return Zed%d().run%d()\n  }\n}\n", k, callee, k, callee, callee)
	case ".swift":
		return fmt.Sprintf("\nclass Zed%d: Zed%d {\n  func run%d() { Zed%d().run%d() }\n}\n", k, callee, k, callee, callee)
	case ".rs":
		return fmt.Sprintf("\npub fn zed%d() { zed%d(); }\n", k, callee)
	case ".java":
		return fmt.Sprintf("\nclass Zed%d extends Zed%d {\n  int run%d() { return new Zed%d().run%d(); }\n}\n", k, callee, k, callee, callee)
	case ".ex", ".exs":
		return fmt.Sprintf("\ndefmodule Zed%d do\n  import Zed%d\n  def run%d, do: run%d()\nend\n", k, callee, k, callee)
	case ".eex", ".heex":
		return fmt.Sprintf("\n<%%= Zed%d.run%d() %%>\n", k, k)
	case ".dart":
		return fmt.Sprintf("\nclass Zed%d extends Zed%d {\n  final Zed%d next;\n  int run%d() {\n    return next.run%d();\n  }\n}\n", k, callee, callee, k, callee)
	case ".php":
		return fmt.Sprintf("\nclass Zed%d extends Zed%d {\n  public function run%d() { return (new Zed%d())->run%d(); }\n}\n", k, callee, k, callee, callee)
	default:
		return fmt.Sprintf("\nexport function zed%d() {\n  return zed%d()\n}\n", k, callee)
	}
}

func (r *randomTree) create(file string) {
	head := ""
	if filepath.Ext(file) == ".go" {
		head = regexp.MustCompile(`(?m)^package \w+\n`).FindString(r.read(file))
	}
	name := fmt.Sprintf("new%d%s", r.step, filepath.Ext(file))
	r.repo.Write(filepath.Join(filepath.Dir(file), name), head+r.snippet(file))
}

func (r *randomTree) nest(string) {
	dir := fmt.Sprintf("py/n%d/a/b", r.step)
	r.repo.Write(dir+"/x.py", r.snippet("x.py"))
	r.repo.Write(dir+"/y.py", r.snippet("y.py"))
}

func (r *randomTree) moveDir(file string) {
	dir := filepath.Dir(file)
	r.move(dir, fmt.Sprintf("moved%d/%s", r.step, filepath.Base(dir)))
}

func (r *randomTree) rename(file string) {
	r.move(file, filepath.Join(filepath.Dir(file), fmt.Sprintf("rn%d%s", r.step, filepath.Ext(file))))
}

// replace moves file over another one of the same language.
func (r *randomTree) replace(file string) {
	var same []string
	for _, f := range r.files() {
		if f != file && filepath.Ext(f) == filepath.Ext(file) {
			same = append(same, f)
		}
	}
	if len(same) > 0 {
		r.move(file, r.pick(same))
	}
}

var firstFunction = regexp.MustCompile(`\b(?:func(?: \([^)]*\))?|fun|fn|def|function) (\w+)`)

// renameFunction renames the first function of file, or gives it its name back, and
// leaves its callers alone.
func (r *randomTree) renameFunction(file string) {
	text := r.read(file)
	if m := firstFunction.FindStringSubmatchIndex(text); m != nil {
		name, renamed := strings.CutSuffix(text[m[2]:m[3]], "2")
		if !renamed {
			name += "2"
		}
		r.repo.Write(file, text[:m[2]]+name+text[m[3]:])
	}
}

var unwritten = regexp.MustCompile(`def perform|function handle|class Billing\n`)

// renameUnwritten is renameFunction for a method that is called without its name.
// Rounds apart, the same one goes away and comes back.
func (r *randomTree) renameUnwritten(string) {
	for _, f := range r.files() {
		if unwritten.MatchString(r.read(f)) && r.rng.IntN(2) == 0 {
			r.renameFunction(f)
		}
	}
}

var linkingCode = regexp.MustCompile(`(?m)^ +(?:has_many|belongs_to) .*\n|^func \(.*\n| < ApplicationRecord`)

// unlink drops an association, a Go method or a superclass, so a link that
// rested on it must go too.
func (r *randomTree) unlink(string) {
	for _, f := range r.files() {
		text := r.read(f)
		if all := linkingCode.FindAllStringIndex(text, -1); len(all) > 0 && r.rng.IntN(3) == 0 {
			at := all[r.rng.IntN(len(all))]
			r.repo.Write(f, text[:at[0]]+text[at[1]:])
			return
		}
	}
}

func (r *randomTree) toggleConfigIgnore(file string) {
	config := "ignore: []\n"
	if strings.Contains(r.read(".sense/config.yml"), "[]") {
		config = fmt.Sprintf("ignore: [\"/%s/\"]\n", filepath.Dir(file))
	}
	r.repo.Write(".sense/config.yml", config)
}

func (r *randomTree) appendToMany(text string) {
	for _, f := range r.files() {
		if r.rng.IntN(2) == 0 {
			r.repo.Write(f, r.read(f)+text)
		}
	}
}

const brokenTail = "\nclass (((\n"

func (r *randomTree) breakSyntax(file string) {
	r.repo.Write(file, r.read(file)+brokenTail)
	r.broken = file
}

// rebuilds holds the dump of a rebuild by the text of the tree it read. A
// seed makes the same edits whichever way the index is brought up to date, so
// the six ways share one rebuild a round where each ran its own.
var rebuilds sync.Map // treeText -> func() []string

// rebuilt dumps a fresh index of the tree, built beside the updated one.
func (r *randomTree) rebuilt() []string {
	build, _ := rebuilds.LoadOrStore(r.treeText(), sync.OnceValue(r.rebuild))
	return build.(func() []string)()
}

func (r *randomTree) rebuild() []string {
	dir := fmt.Sprintf(".rebuilt/%d", r.step)
	if err := os.MkdirAll(filepath.Join(r.repo.Root, dir), 0o755); err != nil {
		r.t.Fatalf("mkdir: %v", err)
	}
	if _, err := scan.Run(context.Background(), scan.Options{
		Root: r.repo.Root, Sense: filepath.Join(r.repo.Root, dir),
		Output: io.Discard, Warnings: io.Discard, EmbeddingsEnabled: true, Embed: true,
	}); err != nil {
		r.t.Fatalf("rebuild: %v", err)
	}
	return r.dump(dir)
}

// treeText is every file a rebuild can read, path and text: all of the tree
// but the indexes, which hold only the config a scan reads.
func (r *randomTree) treeText() string {
	var text strings.Builder
	err := filepath.WalkDir(r.repo.Root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(r.repo.Root, path)
		if d.IsDir() {
			if rel == ".rebuilt" {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(rel, ".sense/") && rel != ".sense/config.yml" {
			return nil
		}
		content, err := os.ReadFile(path)
		fmt.Fprintf(&text, "%s\x00%d\x00%s", rel, len(content), content)
		return err
	})
	if err != nil {
		r.t.Fatalf("read tree: %v", err)
	}
	return text.String()
}

// dump lists the symbols, links and embeddings of an index, one line each,
// naming symbols by path so ids do not matter.
func (r *randomTree) dump(senseDir string) []string {
	idx := r.open(senseDir)
	defer func() { _ = idx.Close() }()
	var lines []string
	for _, q := range []string{
		`SELECT 'symbol ' || f.path || ' ' || s.qualified || ' ' || s.kind || ' ' || s.line_start || '-' || s.line_end
			|| ' in ' || COALESCE(p.qualified, 'none'), ''
			FROM sense_symbols s JOIN sense_files f ON f.id = s.file_id
			LEFT JOIN sense_symbols p ON p.id = s.parent_id`,
		`SELECT 'link ' || e.kind || ' ' || ef.path || ' ' || COALESCE(s.qualified, 'file') || ' -> ' || tf.path || ' ' || t.qualified
			|| ' line ' || COALESCE(e.line, 0) || ' confidence ' || e.confidence, ''
			FROM sense_edges e JOIN sense_files ef ON ef.id = e.file_id
			LEFT JOIN sense_symbols s ON s.id = e.source_id
			JOIN sense_symbols t ON t.id = e.target_id JOIN sense_files tf ON tf.id = t.file_id
			WHERE e.kind != 'temporal'`,
		`SELECT 'call ' || s.qualified || ' -> ' || t.qualified || ' on ' || f.path || ' ' || y.qualified, ''
			FROM sense_call_types c JOIN sense_edges e ON e.id = c.edge_id JOIN sense_symbols s ON s.id = e.source_id
			JOIN sense_symbols t ON t.id = e.target_id JOIN sense_symbols y ON y.id = c.type_id JOIN sense_files f ON f.id = y.file_id`,
		`SELECT 'embedding ' || f.path || ' ' || s.qualified || ' ', m.vector
			FROM sense_embeddings m JOIN sense_symbols s ON s.id = m.symbol_id JOIN sense_files f ON f.id = s.file_id`,
	} {
		rows, err := idx.DB().Query(q)
		if err != nil {
			r.t.Fatalf("dump: %v", err)
		}
		for rows.Next() {
			var line string
			var vector []byte
			if err := rows.Scan(&line, &vector); err != nil {
				r.t.Fatalf("dump: %v", err)
			}
			if len(vector) > 0 {
				line += fmt.Sprintf("%x", sha256.Sum256(vector))[:8]
			}
			lines = append(lines, line)
		}
		if err := rows.Err(); err != nil {
			r.t.Fatalf("dump: %v", err)
		}
		_ = rows.Close()
	}
	slices.Sort(lines)
	return lines
}

// diffLines lists what got lacks and what it has too much of. Both are sorted.
func diffLines(want, got []string) []string {
	count := map[string]int{}
	for _, l := range want {
		count[l]++
	}
	for _, l := range got {
		count[l]--
	}
	var diff []string
	for l, n := range count {
		if n > 0 {
			diff = append(diff, "missing "+l)
		} else if n < 0 {
			diff = append(diff, "extra   "+l)
		}
	}
	sort.Strings(diff)
	return diff
}
