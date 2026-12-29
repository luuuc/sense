package scan_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// One small SwiftUI module spread the way Swift code is: a model in one file,
// its methods and conformance in an extension two folders away, a view that
// reaches the client through it, and decoys sharing the names.
var swiftShop = map[string]string{
	"App/Models/OrdersModel.swift": `final class OrdersModel: ObservableObject {
    @Published var orders: [Order] = []
    let client: Client
    let session: URLSession
    var isStale: Bool { orders.isEmpty }
}
`,
	"App/Services/Orders+Sync.swift": `extension OrdersModel: Syncable {
    func sync() { client.push() }
    func ping() { session.push() }
}
`,
	"App/Services/Client.swift": `struct Client { func push() {} }
struct Decoy { func push() {}; var isStale: Bool { true }; var orders: Int { 0 } }
protocol Syncable { func sync() }
`,
	"App/Views/OrderList.swift": `struct OrderList: View {
    @StateObject private var model = OrdersModel()
    var body: some View {
        header
        Text(model.orders)
        Button("Sync") { model.sync() }
        Button("Push") { model.client.push() }
    }
    var header: some View { Badge(model.isStale) }
}
`,
}

func swiftEdges(t *testing.T, root string) []string {
	t.Helper()
	rows, err := openSnapshotDB(t, root).Query(`
		SELECT e.kind || ' ' || s.qualified || '->' || d.qualified || '@' || round(e.confidence, 1)
		FROM sense_edges e
		JOIN sense_symbols s ON s.id = e.source_id
		JOIN sense_symbols d ON d.id = e.target_id ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

var swiftShopEdges = []string{
	"calls OrderList->OrdersModel@1.0",
	"calls OrderList.body->Client.push@1.0",
	"calls OrderList.body->OrdersModel.sync@1.0",
	"calls OrdersModel.sync->Client.push@1.0",
	"composes OrderList->OrdersModel@1.0",
	"composes OrdersModel->Client@1.0",
	"inherits OrdersModel->Syncable@1.0",
	"references OrderList.body->OrderList.header@1.0",
	"references OrderList.header->OrdersModel.isStale@1.0",
}

func TestSwiftMembersBindAcrossFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, swiftShop)
	mustScan(t, root)
	got := swiftEdges(t, root)
	for _, want := range swiftShopEdges {
		if !slices.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, e := range got {
		// session is a URLSession, no type of this repo: its push is a guess,
		// kept below what blast follows.
		guess := strings.HasPrefix(e, "calls OrdersModel.ping->") && strings.HasSuffix(e, "@0.3")
		if !slices.Contains(swiftShopEdges, e) && !guess {
			t.Errorf("unexpected edge %q", e)
		}
	}
	if p := parentFileOf(t, root, "OrdersModel.sync"); p != filepath.FromSlash("App/Models/OrdersModel.swift") {
		t.Errorf("extension method's parent is in %q", p)
	}
}

// A rescan of any one file has to leave the graph a fresh scan would build,
// though the files its chains walk through were not read again.
func TestSwiftSingleFileRescanMatchesAFreshScan(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, swiftShop)
	mustScan(t, root)
	want := swiftEdges(t, root)
	for path, src := range swiftShop {
		writeFile(t, filepath.Join(root, path), src+"// edited\n")
		mustScan(t, root)
		if got := swiftEdges(t, root); !slices.Equal(got, want) {
			t.Errorf("after editing %s:\ngot  %q\nwant %q", path, got, want)
		}
	}
}

// Two shapes that must not fall back to a same-named member. An enum case
// with a payload is written like a call on its type. And a file that only
// adds an init has no symbol of its own, yet it is Swift like any other.
func TestSwiftMissedMemberIsNoConfidentEdge(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"Endpoint.swift":   "enum Endpoint { case translate(id: Int) }\n",
		"Row.swift":        "struct Row { func translate() {}; var id: Int { 1 } }\n",
		"Use.swift":        "struct Use { func run() { send(Endpoint.translate(id: 1)) } }\n",
		"Item.swift":       "struct Item { let name: String }\n",
		"Item+Mock.swift":  "extension Item { init(other: Remote) { self.init(name: other.id) } }\n",
		"RemoteItem.swift": "struct Remote { let id: Int }\n",
	})
	mustScan(t, root)
	for _, e := range swiftEdges(t, root) {
		if strings.HasSuffix(e, "->Row.translate@0.3") {
			continue
		}
		if strings.Contains(e, "->Row.") {
			t.Errorf("fell back by name: %q", e)
		}
	}
}

// An app adds its own protocol to an Apple type to stand in for it in tests.
// A call on the Apple type still runs Apple's method: the protocol only asks
// for one of that shape. One the protocol implements too may be either's, so it
// is a guess. What only the app implements is the app's, on any type, and so is
// what it adds to the Apple type itself.
func TestSwiftCallOnAnAppleTypeIsNotTheProtocolsItAdopts(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"Opener.swift":         "protocol Opener { func openPage(); func store(); func isPad(); func announce() }\nextension Opener { func store() {} }\n",
		"Opener+Default.swift": "extension Opener { func announce() {}; func shine() {} }\n",
		"Apple.swift":          "extension UIApplication: Opener { func isPad() {}; func twice() { openPage(); store() } }\n",
		"Browser.swift":        "class Browser: Opener { func openPage() {} }\n",
		"Use.swift": `struct Use {
    let browser: Browser
    let app: UIApplication
    func apple() { UIApplication.shared.openPage() }
    func field() { app.openPage() }
    func fallback() { UIApplication.shared.announce() }
    func sameFile() { UIApplication.shared.store() }
    func appOnly() { UIApplication.shared.shine() }
    func added() { UIApplication.shared.isPad() }
    func ours() { browser.openPage() }
}
`,
	})
	mustScan(t, root)
	var got []string
	for _, e := range swiftEdges(t, root) {
		if strings.HasPrefix(e, "calls ") {
			got = append(got, e)
		}
	}
	want := []string{
		"calls UIApplication.twice->Browser.openPage@0.3", // a bare name is a guess, below blast's floor
		"calls Use.added->UIApplication.isPad@1.0",
		"calls Use.appOnly->Opener.shine@1.0",
		"calls Use.fallback->Opener.announce@0.3",
		"calls Use.ours->Browser.openPage@1.0",
		"calls Use.sameFile->Opener.store@0.3",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// A class or struct stores what its protocols ask for, and a stored property
// is no symbol. Reading it is not a use of the protocol, nor of whatever else
// has that name. A value typed as the protocol does use it.
func TestSwiftStoredPropertyIsNotTheRequirementItMeets(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"Taxed.swift":  "protocol Taxed { var siteID: Int { get }; var onDone: (() -> Void)? { get }; func total() -> Int }\nextension Taxed { func label() {} }\n",
		"Global.swift": "func onDone() {}\n",
		"Alias.swift":  "typealias Order = Kit.Order\n",
		"Order.swift":  "struct Order: Taxed { let siteID: Int; var onDone: (() -> Void)?; func total() -> Int { 1 } }\n",
		"Order+Sync.swift": `extension Order {
    func sync() { send(siteID); onDone?(); label() }
}
`,
		"Use.swift": `struct Use {
    let order: Order
    let taxed: Taxed
    func stored() { send(order.siteID); order.onDone?() }
    func method() { order.total(); order.label() }
    func throughTheProtocol() { send(taxed.siteID); taxed.total() }
}
`,
	})
	mustScan(t, root)
	var got []string
	for _, e := range swiftEdges(t, root) {
		if strings.HasPrefix(e, "calls ") || strings.HasPrefix(e, "references ") {
			got = append(got, e)
		}
	}
	want := []string{
		"calls Order.sync->Taxed.label@1.0",
		"calls Use.method->Order.total@1.0",
		"calls Use.method->Taxed.label@1.0",
		"calls Use.throughTheProtocol->Taxed.total@1.0",
		"references Use.throughTheProtocol->Taxed.siteID@1.0",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// An app adds its own version of a method an Apple type already has, under the
// same name with other labels. The labels tell whose a call is.
func TestSwiftLabelsTellAnAppleMethodFromTheAppsOverload(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const use = `class Screen: UIViewController {
    func apple() { Task.sleep(nanoseconds: 1); present(self, animated: true) }
    func ours() { Task.sleep(for: 1); present(controller: 1, from: 2) }
    func otherFile() { Task.sleep(until: 1) }
    func trailing() { add(1) { } }
    func own(o: Own) { o.run(a: 1) }
}
`
	writeTree(t, root, map[string]string{
		"Task+App.swift":       "extension Task {\n    static func sleep(interval: Double) {}\n    static func sleep(for d: Int, tolerance: Int = 0) {}\n}\n",
		"Task+More.swift":      "extension Task { static func sleep(until d: Int) {} }\n",
		"Controller+App.swift": "extension UIViewController {\n    func present(controller: Int, from: Int) {}\n    func add(_ c: Int, done: () -> Void) {}\n}\n",
		"Own.swift":            "class Own { func run(a: Int) {} }\nextension Own { func run(b: Int) {} }\n",
		"Use.swift":            use,
	})
	want := []string{
		"calls Screen.otherFile->Task.sleep@0.8",
		"calls Screen.ours->Task.sleep@0.8",
		"calls Screen.ours->UIViewController.present@1.0",
		"calls Screen.own->Own.run@1.0",
		"calls Screen.trailing->UIViewController.add@1.0",
	}
	for _, step := range []string{"a fresh scan", "a rescan of the caller alone"} {
		mustScan(t, root)
		if got := swiftCalls(t, root); !slices.Equal(got, want) {
			t.Errorf("%s: got  %q\nwant %q", step, got, want)
		}
		writeTree(t, root, map[string]string{"Use.swift": use + "\n"})
	}
	// Once the app's version is renamed, the call is Apple's.
	writeTree(t, root, map[string]string{
		"Task+More.swift": "extension Task { static func sleep(till d: Int) {} }\n",
		"Use.swift":       use + "\n\n",
	})
	mustScan(t, root)
	if got := swiftCalls(t, root); !slices.Equal(got, want[1:]) {
		t.Errorf("after a rename: got  %q\nwant %q", got, want[1:])
	}
}

// The app's overload can also come from a protocol it makes the Apple type
// adopt.
func TestSwiftLabelsTellAnAppleMethodFromAnAdoptedProtocols(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"Storing.swift": "protocol Storing {}\nextension Storing { func value(for k: Int) {} }\nextension UserDefaults: Storing {}\n",
		"Use.swift": `extension UserDefaults {
    func bareApple() { value(forKey: "a") }
    func bareOurs() { value(for: 1) }
}
class Screen {
    let d: UserDefaults
    func apple() { d.value(forKey: "a") }
    func ours() { d.value(for: 1) }
}
`,
	})
	mustScan(t, root)
	want := []string{"calls Screen.ours->Storing.value@1.0", "calls UserDefaults.bareOurs->Storing.value@1.0"}
	if got := swiftCalls(t, root); !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// What a type outside the repo adopts, and what a repo type inherits from
// outside it, has no symbol at one end. A rescan of another file still has to
// know it, and forget it once the code drops it.
func TestSwiftRescanKnowsBasesOutsideTheRepo(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const use = `class Client {
    let d: UserDefaults
    func read() { d.value(for: 1) }
}
extension Screen { func open() { present(controller: 1) } }
extension Shop.Express { func go() { ring() } }
`
	const adopts = "extension UserDefaults: Storing {}\n"
	writeTree(t, root, map[string]string{
		"Storing.swift":        "protocol Storing {}\nextension Storing { func value(for k: Int) {} }\n",
		"Adopts.swift":         adopts,
		"Screen.swift":         "class Screen: UIViewController {}\n",
		"Shop.swift":           "class Shop {\n    class Till { func ring() {} }\n    class Express: Till {}\n}\n",
		"Controller+App.swift": "extension UIViewController { func present(controller: Int) {} }\n",
		"Use.swift":            use,
	})
	opens := "calls Screen.open->UIViewController.present@1.0"
	reads := "calls Client.read->Storing.value@1.0"
	guess := "calls Client.read->Storing.value@0.3"
	rings := "calls Shop.Express.go->Shop.Till.ring@1.0"
	for i, step := range []struct {
		name string
		edit map[string]string
		want []string
	}{
		{"a fresh scan", nil, []string{reads, opens, rings}},
		{"the caller alone", nil, []string{reads, opens, rings}},
		{"the adoption dropped", map[string]string{"Adopts.swift": "// nothing\n"}, []string{guess, opens, rings}},
		{"the adoption back", map[string]string{"Adopts.swift": adopts}, []string{reads, opens, rings}},
	} {
		files := map[string]string{"Use.swift": use + strings.Repeat("\n", i)}
		maps.Copy(files, step.edit)
		writeTree(t, root, files)
		mustScan(t, root)
		if got := swiftCalls(t, root); !slices.Equal(got, step.want) {
			t.Errorf("%s: got  %q\nwant %q", step.name, got, step.want)
		}
	}
	// A deleted file takes its bases along.
	if err := os.Remove(filepath.Join(root, "Adopts.swift")); err != nil {
		t.Fatal(err)
	}
	writeTree(t, root, map[string]string{"Use.swift": use + "// again\n"})
	mustScan(t, root)
	if got, want := swiftCalls(t, root), []string{guess, opens, rings}; !slices.Equal(got, want) {
		t.Errorf("the adoption's file deleted: got  %q\nwant %q", got, want)
	}
}

func swiftCalls(t *testing.T, root string) []string {
	t.Helper()
	return slices.DeleteFunc(swiftEdges(t, root), func(e string) bool { return !strings.HasPrefix(e, "calls ") })
}

// A weak or unowned property keeps nothing alive, so its type does not hold
// the object, but a call through it is as typed as any other. A rescan that
// does not re-read the property's file must type it the same.
func TestSwiftNonOwningPropertyTypesCallsWithoutHolding(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"Store.swift": "final class Store { func push() {} }\nfinal class Other { func push() {} }\n",
		"Model.swift": "final class Model {\n    weak var store: Store?\n    unowned let other: Other\n}\n",
		"Sync.swift":  "extension Model {\n    func sync() { store?.push(); other.push() }\n}\n",
	})
	want := []string{
		"calls Model.sync->Other.push@1.0",
		"calls Model.sync->Store.push@1.0",
		"references Model->Other@1.0",
		"references Model->Store@1.0",
	}
	mustScan(t, root)
	if got := swiftEdges(t, root); !slices.Equal(got, want) {
		t.Errorf("fresh scan:\n got %v\nwant %v", got, want)
	}
	writeTree(t, root, map[string]string{
		"Sync.swift": "extension Model {\n    func sync() { store?.push(); other.push() }\n}\n// touched\n",
	})
	mustScan(t, root)
	if got := swiftEdges(t, root); !slices.Equal(got, want) {
		t.Errorf("after rescanning the extension alone:\n got %v\nwant %v", got, want)
	}
}
