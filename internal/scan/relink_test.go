package scan_test

import (
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/scan/scantest"
)

// matchesARebuild scans before, applies the edits on both kinds of update, one
// update per step, and requires the index a rebuild gives each time. An empty
// text removes the file.
func matchesARebuild(t *testing.T, before map[string]string, steps ...map[string]string) {
	t.Helper()
	useFakeEmbedder(t)
	for how, update := range map[string]func(*randomTree){"scan": (*randomTree).updateByScan, "live": (*randomTree).updateLive} {
		t.Run(how, func(t *testing.T) {
			tree := &randomTree{t: t, repo: scantest.NewRepo(t, before), seen: map[string]string{}}
			tree.repo.Write(".sense/config.yml", "ignore: []\n")
			update(tree)
			for i, step := range steps {
				for rel, text := range step {
					if text == "" {
						tree.remove(rel)
					} else {
						tree.repo.Write(rel, text)
					}
				}
				update(tree)
				tree.step++
				if diff := diffLines(tree.rebuilt(), tree.dump(".sense")); len(diff) > 0 {
					t.Errorf("step %d differs from a rebuild:\n  %s", i+1, strings.Join(diff, "\n  "))
				}
			}
		})
	}
}

// Moves that make a symbol visible to a file that could not see it. No link
// leads from that file to the symbol, so only its text says it is concerned.
func TestAMoveThatOpensASymbolToOtherFiles(t *testing.T) {
	const (
		pay   = "class Pay\n  def charge\n  end\nend\n"
		clock = "package clock\n\nfunc Now() int { return 1 }\n"
	)
	for name, tc := range map[string]struct{ before, move map[string]string }{
		"out of the tests": {
			map[string]string{"spec/support/pay.rb": pay, "app/order.rb": "class Order\n  def close\n    Pay.new.charge\n  end\nend\n"},
			map[string]string{"spec/support/pay.rb": "", "app/pay.rb": pay},
		},
		"into the imported package": {
			map[string]string{"go.mod": "module example.com/app\n", "old/clock/clock.go": clock,
				"run/run.go": "package run\n\nimport \"example.com/app/clock\"\n\nfunc Run() { clock.Now() }\n"},
			map[string]string{"old/clock/clock.go": "", "clock/clock.go": clock},
		},
	} {
		t.Run(name, func(t *testing.T) { matchesARebuild(t, tc.before, tc.move) })
	}
}

// go.rs reaches the type of orders through App, and never names State, whose
// field changes type.
func TestAFieldReachedThroughAnotherType(t *testing.T) {
	state := func(repo string) string {
		return "use crate::repo::*;\npub struct State {\n    pub orders: " + repo + ",\n}\n"
	}
	matchesARebuild(t, map[string]string{
		"Cargo.toml":   "[package]\nname = \"shop\"\n",
		"src/lib.rs":   "pub mod app;\npub mod go;\npub mod repo;\npub mod state;\n",
		"src/app.rs":   "use crate::state::State;\npub struct App {\n    pub state: State,\n}\n",
		"src/go.rs":    "use crate::app::App;\npub fn go(app: App) {\n    app.state.orders.insert();\n}\n",
		"src/repo.rs":  "pub struct Orders;\nimpl Orders {\n    pub fn insert(&self) {}\n}\npub struct Carts;\nimpl Carts {\n    pub fn insert(&self) {}\n}\n",
		"src/state.rs": state("Orders"),
	}, map[string]string{"src/state.rs": state("Carts")})
}

// The counts a scan prints are about edits. A file linked again because of one
// is neither changed nor counted twice.
func TestAFileLinkedAgainIsNotCountedAsChanged(t *testing.T) {
	useFakeEmbedder(t)
	tree := newRandomTree(t, 0)
	first, _ := tree.repo.Scan(scan.Options{})
	tree.renameFunction("app/models/order.rb") // Billing and OrderSpec call it
	res, _ := tree.repo.Scan(scan.Options{})
	if res.Changed != 1 || res.Skipped != first.Indexed-1 || res.Indexed != first.Indexed {
		t.Errorf("changed %d, skipped %d, indexed %d, want 1, %d, %d",
			res.Changed, res.Skipped, res.Indexed, first.Indexed-1, first.Indexed)
	}
}

// Both superclasses have the same last word. The caller's method is found on
// another one, though no name changed. In C# not even the class line did.
func TestASuperclassOfTheSameNameElsewhere(t *testing.T) {
	csharp := func(namespace string) string {
		return "namespace " + namespace + " {\n  public class Repo { public void Save() {} }\n}\n"
	}
	for name, tc := range map[string]struct{ before, edit map[string]string }{
		"ruby": {
			map[string]string{
				"shop.rb":   "module Shop\n  class Order\n    def ship\n    end\n  end\nend\n",
				"store.rb":  "module Store\n  class Order\n    def ship\n    end\n  end\nend\n",
				"parcel.rb": "class Parcel < Shop::Order\nend\n",
				"caller.rb": "class Caller\n  def run\n    Parcel.new.ship\n  end\nend\n",
			},
			map[string]string{"parcel.rb": "class Parcel < Store::Order\nend\n"},
		},
		"csharp using": {
			map[string]string{
				"a.cs":       csharp("A"),
				"b.cs":       csharp("B"),
				"service.cs": "using A;\nnamespace S {\n  public class Service : Repo { }\n}\n",
				"run.cs":     "using S;\nnamespace R {\n  public class Run { private readonly Service _s; public void Go() { _s.Save(); } }\n}\n",
			},
			map[string]string{"service.cs": "using B;\nnamespace S {\n  public class Service : Repo { }\n}\n"},
		},
		"go embedding": {
			map[string]string{
				"go.mod":     "module example.com/app\n",
				"shop/s.go":  "package shop\n\ntype Base struct{}\n\nfunc (Base) Ship() {}\n",
				"store/s.go": "package store\n\ntype Base struct{}\n\nfunc (Base) Ship() {}\n",
				"app/p.go":   "package app\n\nimport \"example.com/app/shop\"\n\ntype Parcel struct{ shop.Base }\n",
				"app/run.go": "package app\n\nfunc run(p Parcel) { p.Ship() }\n",
			},
			map[string]string{"app/p.go": "package app\n\nimport \"example.com/app/store\"\n\ntype Parcel struct{ store.Base }\n"},
		},
		"php": {
			map[string]string{
				"Shop.php":   "<?php\nnamespace Shop;\nclass Order { public function ship() {} }\n",
				"Store.php":  "<?php\nnamespace Store;\nclass Order { public function ship() {} }\n",
				"Parcel.php": "<?php\nclass Parcel extends \\Shop\\Order { }\n",
				"Caller.php": "<?php\nclass Caller { public function run() { $p = new Parcel(); $p->ship(); } }\n",
			},
			map[string]string{"Parcel.php": "<?php\nclass Parcel extends \\Store\\Order { }\n"},
		},
		"kotlin import": {
			map[string]string{
				"a/Repo.kt":  "package a\n\nopen class Repo {\n  fun save() {}\n}\n",
				"b/Repo.kt":  "package b\n\nopen class Repo {\n  fun save() {}\n}\n",
				"s/Items.kt": "package s\n\nimport a.Repo\n\nclass Items : Repo()\n",
				"r/Run.kt":   "package r\n\nimport s.Items\n\nclass Run(val items: Items) {\n  fun go() { items.save() }\n}\n",
			},
			map[string]string{"s/Items.kt": "package s\n\nimport b.Repo\n\nclass Items : Repo()\n"},
		},
	} {
		t.Run(name, func(t *testing.T) { matchesARebuild(t, tc.before, tc.edit) })
	}
}

// A barrel declares nothing, so changing what it forwards changes no name, but
// the files that import through it now reach another function.
func TestABarrelThatForwardsAnotherFile(t *testing.T) {
	const load = "export function load() {\n  return 1\n}\n"
	page := func(module string) string {
		return "import { load } from '" + module + "'\n\nexport function page() {\n  return load()\n}\n"
	}
	for name, tc := range map[string]struct{ before, edit map[string]string }{
		"everything": {
			map[string]string{"src/index.ts": "export * from './a'\n"},
			map[string]string{"src/index.ts": "export * from './b'\n"},
		},
		"one name": {
			map[string]string{"src/index.ts": "export { load } from './a'\n"},
			map[string]string{"src/index.ts": "export { load } from './b'\n"},
		},
		"through another barrel": {
			map[string]string{"src/index.ts": "export * from './a'\n", "src/more/index.ts": "export * from '../b'\n"},
			map[string]string{"src/index.ts": "export * from './more'\n"},
		},
		"by alias": {
			map[string]string{"src/index.ts": "export * from '@/a'\n", "tsconfig.json": `{"compilerOptions": {"paths": {"@/*": ["./src/*"]}}}`},
			map[string]string{"src/index.ts": "export * from '@/b'\n"},
		},
		"added": {
			map[string]string{},
			map[string]string{"src/index.ts": "export * from './b'\n"},
		},
		"instead of a package outside the repo": {
			map[string]string{"src/index.ts": "export * from 'lodash'\n"},
			map[string]string{"src/index.ts": "export * from './b'\n"},
		},
		"removed": {
			map[string]string{"src/index.ts": "export * from './b'\n"},
			map[string]string{"src/index.ts": ""},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tc.before["src/a.ts"], tc.before["src/b.ts"], tc.before["src/page.ts"] = load, load, page("./index")
			matchesARebuild(t, tc.before, tc.edit)
		})
	}
}

// A relation prefers a class in a models module, so moving a class into one
// can take the relation over from a file it does not pass on the way.
func TestAClassMovedIntoAModelsModuleTakesTheRelation(t *testing.T) {
	line := "class Line:\n    pass\n"
	matchesARebuild(t, map[string]string{
		"api/types.py":   line,
		"shop/models.py": "from django.db import models\n\n\nclass Order(models.Model):\n    line = models.ForeignKey('Line', on_delete=models.CASCADE)\n",
		"zed/things.py":  line,
	}, map[string]string{"zed/things.py": "", "zed/models.py": line})
}

// Linking a Swift file again must keep what the index knows of its extensions.
// The first step links Pause.swift again, the second edits a caller of the
// framework's own sleep, which the repo's extension does not declare.
func TestALinkedAgainSwiftExtensionKeepsItsFunctions(t *testing.T) {
	const load = "class Loader {\n  func load() { Task.sleep(nanoseconds: 5) }\n}\n"
	matchesARebuild(t, map[string]string{
		"Pause.swift": "extension Task {\n  static func sleep(for seconds: Int) { Clock().tick() }\n}\n",
		"Load.swift":  load,
	},
		map[string]string{"Clock.swift": "class Clock {\n  func tick() {}\n}\n"},
		map[string]string{"Load.swift": load + "\n"})
}

// A Swift extension finds its type by the nearest folder, and any language's
// class of that name counts. Moving the Ruby one away settles a tie, though
// the extension only names the type.
func TestAnExtensionFindsItsTypeWhenATieEnds(t *testing.T) {
	matchesARebuild(t, map[string]string{
		"x/ext/Reopen.swift": "extension Order {\n  func reopen() {}\n}\n",
		"x/type/Order.swift": "class Order {\n}\n",
		"x/backend/order.rb": "class Order\nend\n",
	}, map[string]string{"x/backend/order.rb": "", "backend/order.rb": "class Order\nend\n"})
}

// "resources :orders" links to OrdersController#index without the word index,
// so nothing in routes.rb names an action the controller gains or loses.
func TestARouteFollowsTheActionsOfItsController(t *testing.T) {
	useFakeEmbedder(t)
	const (
		with    = "class OrdersController\n  def index\n  end\nend\n"
		without = "class OrdersController\nend\n"
	)
	for name, tc := range map[string]struct{ before, after string }{
		"gained": {without, with},
		"lost":   {with, without},
	} {
		t.Run(name, func(t *testing.T) {
			matchesARebuild(t, map[string]string{
				"config/routes.rb":                     "Rails.application.routes.draw do\n  resources :orders\nend\n",
				"app/controllers/orders_controller.rb": tc.before,
			}, map[string]string{"app/controllers/orders_controller.rb": tc.after})
		})
	}
}

// A file can link to a symbol without writing its name, so nothing in its text
// tells that the symbol went away or came back.
func TestASymbolItsUsersDoNotNameComesBack(t *testing.T) {
	for name, tc := range map[string]struct{ file, with, without, user, caller string }{
		"a job's perform": {
			"app/workers/pay_worker.rb",
			"class PayWorker\n  def perform(id)\n  end\nend\n", "class PayWorker\nend\n",
			"app/models/order.rb", "class Order\n  def close\n    PayWorker.perform_async(1)\n  end\nend\n",
		},
		"a method called with super": {
			"app/models/base.rb",
			"class Base\n  def total\n  end\nend\n", "class Base\nend\n",
			"app/models/order.rb", "class Order < Base\n  def total\n    super\n  end\nend\n",
		},
		"a listener's handle": {
			"app/Listeners/SendMail.php",
			"<?php\nnamespace App\\Listeners;\nclass SendMail {\n    public function handle($e) {}\n}\n",
			"<?php\nnamespace App\\Listeners;\nclass SendMail {\n}\n",
			"app/Providers/EventServiceProvider.php",
			"<?php\nuse App\\Events\\Shipped;\nuse App\\Listeners\\SendMail;\nclass EventServiceProvider {\n    protected $listen = [\n        Shipped::class => [SendMail::class],\n    ];\n}\n",
		},
		"a queued job's handle": {
			"app/Jobs/SendInvoice.php",
			"<?php\nnamespace App\\Jobs;\nclass SendInvoice {\n    public function handle() {}\n}\n", "<?php\nnamespace App\\Jobs;\nclass SendInvoice {\n}\n",
			"app/Order.php", "<?php\nnamespace App;\nuse App\\Jobs\\SendInvoice;\nclass Order {\n    public function close() { SendInvoice::dispatch(); }\n}\n",
		},
		"a middleware's handle": {
			"app/Middleware/Admin.php",
			"<?php\nnamespace App\\Middleware;\nclass Admin {\n    public function handle() {}\n}\n", "<?php\nnamespace App\\Middleware;\nclass Admin {\n}\n",
			"app/Kernel.php", "<?php\nnamespace App;\nuse App\\Middleware\\Admin;\nclass Kernel {\n    protected $middlewareAliases = ['admin' => Admin::class];\n}\n",
		},
		"a controller that is one action": {
			"app/Http/ShowHome.php",
			"<?php\nnamespace App\\Http;\nclass ShowHome {\n    public function __invoke() {}\n}\n", "<?php\nnamespace App\\Http;\nclass ShowHome {\n}\n",
			"routes/web.php", "<?php\nuse App\\Http\\ShowHome;\nRoute::get('/', ShowHome::class);\n",
		},
		"the class a test is named after": {
			"app/models/order.rb", "class Order\nend\n", "class Other\nend\n",
			"test/shop/paying_test.rb", "class OrderTest < ActiveSupport::TestCase\n  def test_valid\n  end\nend\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			matchesARebuild(t, map[string]string{tc.file: tc.with, tc.user: tc.caller},
				map[string]string{tc.file: tc.without}, map[string]string{tc.file: tc.with})
		})
	}
}
