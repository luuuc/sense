package scan_test

import (
	"slices"
	"strings"
	"testing"
)

// dartShop is an app and a package beside it. wantDart lists what each of its
// files reaches.
var dartShop = map[string]string{
	"pubspec.yaml":           "name: shop\n",
	"core/pubspec.yaml":      "name: 'core'\n",
	"core/lib/core.dart":     "export 'src/store.dart';\nexport 'src/keep.dart';\n",
	"core/lib/src/keep.dart": "import 'store.dart';\nextension Kept on Store {\n  void keep() => save();\n}\nextension Many<T> on List<T> {\n  T middle() => this[0];\n}\n",
	"core/lib/src/store.dart": `
part 'store_part.dart';
class History { void save() => _flush(); }
class CoinHistory extends History { @override void save() {} void mine() {} }
abstract class Store<T extends History> {
  Store(this.history);
  final T history;
  static void open() {}
  Future<T> load() async => history;
  Future<void> save() => history.save();
}
mixin Loud { void shout() {} void save() {} }
typedef Coins = Store<CoinHistory>;
History latest = History();
`,
	"core/lib/src/store_part.dart": "part of 'store.dart';\nvoid _flush() => latest.save();\n",

	// Another History, which nothing imports.
	"lib/history.dart": "class History { void save() {} }\n",

	"lib/wallet.dart": `
import 'package:core/core.dart';
class Wallet extends Store<CoinHistory> {
  Wallet(super.history);
  final Coins coins;
  final Map<String, Wallet> byId;
  final Wallet Function() open;
  void pay() {
    history.mine();
    coins.history.mine();
    save();
    super.save();
    keep();
  }
  void many(List<Wallet> all) async {
    all.first.pay();
    all.where(ok).toList().last.pay();
    byId.values.first.pay();
    byId['1']!.pay();
    all.middle().pay();
    open().pay();
    open.call().pay();
    (await load()).mine();
    (await all).first.pay();
    all.length.pay();
  }
}
class Loudest extends Wallet with Loud {
  void both() { save(); shout(); }
}
`,
	"lib/named.dart": `
import 'package:core/core.dart' as c;
import 'package:gone/gone.dart' as g;
import 'wallet.dart';
void save() {}
void named(c.CoinHistory h) {
  save();
  c.latest.save();
  c.Store.open();
  c.missing();
  g.History();
  h.mine();
  latest.save();
}
int get size => 1;
set size(int v) => print(size);
`,
	"lib/guess.dart": `
import 'wallet.dart';
void guess(dynamic d, Unknown u, List<Unknown> all) {
  d.mine();
  d.save();
  d.nowhere();
  u.shout();
  u.shout;
  Unknown.of(1);
  all.first.mine();
  getIt.get<Wallet>().pay();
  getIt<Wallet>().pay();
  _flush();
}
`,
	// What a mixin is on declares members that the class it is mixed into has the
	// code of, a level further up.
	"lib/mixed.dart": `
import 'package:core/core.dart';
mixin Accounts on Store<History> { void rename() => save(); }
class Safe extends Store<History> { Future<void> save() async {} }
class Safer extends Safe {}
class Coin extends Safer with Accounts {}
class Fake implements Coin {}
void mixed(Coin c, Fake f) { c.save(); c.rename(); c.load(); f.rename(); }
`,
	// Types that go around in circles end somewhere.
	"lib/loop.dart": `
typedef A = B;
typedef B = A;
class Ring<T extends Ring<T>> extends Ring<T> {
  final next = other.next;
  T self() => self().self();
}
final other = again;
final again = other;
void loop(A a, Ring r) { a.go(); r.next.go(); r.self().self().nowhere(); again.go(); }
`,
}

var wantDart = map[string][]string{
	"lib/wallet.dart": {
		"Loudest inherits core/lib/src/store.dart Loud 1",
		"Loudest inherits lib/wallet.dart Wallet 1",
		"Loudest.both calls core/lib/src/store.dart Loud.save 1",
		"Loudest.both calls core/lib/src/store.dart Loud.shout 1",
		"Wallet inherits core/lib/src/store.dart Store 1",
		"Wallet.many calls core/lib/src/keep.dart List.middle 1",
		"Wallet.many calls core/lib/src/store.dart CoinHistory.mine 1",
		"Wallet.many calls core/lib/src/store.dart Store.load 1",
		"Wallet.many calls lib/wallet.dart Wallet.pay 1",
		"Wallet.pay calls core/lib/src/keep.dart Store.keep 1",
		"Wallet.pay calls core/lib/src/store.dart CoinHistory.mine 1",
		"Wallet.pay calls core/lib/src/store.dart Store.save 1",
	},
	"lib/named.dart": {
		"named calls core/lib/src/store.dart CoinHistory.mine 1",
		"named calls core/lib/src/store.dart History.save 1",
		"named calls core/lib/src/store.dart Store.open 1",
		"named calls lib/named.dart save 1",
		"named references core/lib/src/store.dart Store 1",
		"named references core/lib/src/store.dart latest 1",
	},
	"lib/mixed.dart": {
		"Accounts inherits core/lib/src/store.dart Store 1",
		"Accounts.rename calls core/lib/src/store.dart Store.save 1",
		"Coin inherits lib/mixed.dart Accounts 1",
		"Coin inherits lib/mixed.dart Safer 1",
		"Fake inherits lib/mixed.dart Coin 1",
		"Safe inherits core/lib/src/store.dart Store 1",
		"Safer inherits lib/mixed.dart Safe 1",
		"mixed calls core/lib/src/store.dart Store.load 1",
		"mixed calls lib/mixed.dart Accounts.rename 1",
		"mixed calls lib/mixed.dart Safe.save 1",
	},
	"lib/guess.dart": {
		"guess calls core/lib/src/store.dart CoinHistory.mine 0.3",
		"guess calls lib/wallet.dart Wallet.pay 1",
	},
	"core/lib/src/keep.dart": {
		"Store.keep calls core/lib/src/store.dart Store.save 1",
	},
	"core/lib/src/store.dart": {
		"CoinHistory inherits core/lib/src/store.dart History 1",
		"History.save calls core/lib/src/store_part.dart _flush 1",
		"Store.save calls core/lib/src/store.dart History.save 1",
		"latest calls core/lib/src/store.dart History 1",
	},
	"core/lib/src/store_part.dart": {
		"_flush calls core/lib/src/store.dart History.save 1",
		"_flush references core/lib/src/store.dart latest 1",
	},
}

func checkDart(t *testing.T, root string) {
	t.Helper()
	for file, want := range wantDart {
		var got []string
		for _, l := range fileLinks(t, root, file) {
			got = append(got, trimZero(l))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s reaches\n%s\nwant\n%s", file, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

func TestDartCallsFollowTypesAcrossFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, dartShop)
	mustScan(t, root)
	checkDart(t, root)

	// Each file alone, the others read from the index.
	for _, file := range []string{"lib/wallet.dart", "core/lib/src/store.dart"} {
		writeTree(t, root, map[string]string{file: dartShop[file] + "// changed\n"})
		mustScan(t, root)
		checkDart(t, root)
	}
}

// A part sees what the file it belongs to imports, so an import added there
// links the part, which did not change.
func TestDartPartFollowsTheImportsOfItsFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"lib/pay.dart":       "void charge() {}\n",
		"lib/cart.dart":      "part 'cart_part.dart';\n",
		"lib/cart_part.dart": "part of 'cart.dart';\nvoid pay() => charge();\n",
	})
	mustScan(t, root)
	if got := fileLinks(t, root, "lib/cart_part.dart"); len(got) != 0 {
		t.Errorf("nothing imports pay.dart, got %q", got)
	}
	writeTree(t, root, map[string]string{"lib/cart.dart": "import 'pay.dart';\npart 'cart_part.dart';\n"})
	mustScan(t, root)
	if got := fileLinks(t, root, "lib/cart_part.dart"); !slices.Equal(got, []string{"pay calls lib/pay.dart charge 1.0"}) {
		t.Errorf("got %q, want the call to charge", got)
	}
}

// Flutter runs the build a State takes over from the class it extends, so the
// widget reaches it though its own State never writes one.
func TestDartWidgetRunsTheBuildItsStateInherits(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"lib/base.dart": `
abstract class InfoState<W extends StatefulWidget> extends State<W> {
  @override
  void initState() {}
  @override
  Widget build(BuildContext context) => Text('a');
}
`,
		"lib/note.dart": `
import 'base.dart';
import 'keyed.dart';
class NotePage extends StatefulWidget {
  @override
  State<NotePage> createState() => _NotePageState();
}
class _NotePageState extends InfoState<NotePage> {
  @override
  void didUpdateWidget(NotePage old) {}
}
class CardPage extends StatefulWidget {
  @override
  State<CardPage> createState() => _CardPageState();
}
class _CardPageState extends KeyedState<String, CardPage> {}
`,
		"lib/keyed.dart": `
abstract class KeyedState<K, W extends StatefulWidget> extends State<W> {
  @override
  Widget build(BuildContext context) => Text('k');
}
`,
	})
	mustScan(t, root)
	got := append(fileLinks(t, root, "lib/note.dart"), fileLinks(t, root, "lib/keyed.dart")...)
	for _, want := range []string{
		"NotePage calls lib/base.dart InfoState.build 1.0",
		"NotePage calls lib/base.dart InfoState.initState 1.0",
		"NotePage calls lib/note.dart _NotePageState.didUpdateWidget 1.0",
		// the widget is a type parameter, or one of several: the state stands in
		"KeyedState calls lib/keyed.dart KeyedState.build 1.0",
		"_CardPageState calls lib/keyed.dart KeyedState.build 1.0",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, strings.Join(got, "\n"))
		}
	}
}
