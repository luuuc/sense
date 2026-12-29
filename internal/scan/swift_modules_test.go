package scan_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Two local packages and an app. Models declares a List, which every view
// file importing both would otherwise be bound to; Theme exists twice; and
// Cart is declared where Shop's files never import it.
var swiftModules = map[string]string{
	"Packages/Models/Package.swift": `let package = Package(name: "Models", targets: [.target(name: "Models")])`,
	"Packages/Models/Sources/Models/List.swift": `public struct List { public let id: Int }
public struct Order { public func pay() {} }
public struct Theme { public func apply() {} }
public struct Panel { public struct Color {} }
`,
	"Packages/Kit/Package.swift":          `let package = Package(name: "Kit", targets: [.target(name: "Cart", path: "Code/Basket")])`,
	"Packages/Kit/Code/Basket/Cart.swift": "public struct Cart { public func empty() {} }\npublic struct Theme { public func apply() {} }\n",
	"App/Base.swift":                      "class Base { func refresh() {} }\nextension Base { func reload() {} }\n",
	"App/ios/Tab.swift":                   "struct Tab { func close() {} }\n",
	"App/macos/Tab.swift":                 "struct Tab { func close() {} }\n",
	"App/macos/Window/Bar.swift":          "struct Bar { func hide() { Tab().close() } }\n",
	"App/Screen.swift": `import SwiftUI
import Models
struct Screen: View {
    var body: some View { List { Order().pay() }; Color(red: 1) }
    func all() -> [Models.List] { [Models.List(id: 1)] }
}
`,
	"App/Lonely.swift":     "struct Lonely { func run() { Cart().empty(); Order().pay() } }\n",
	"App/Basket.swift":     "import Cart\nstruct Basket { func run() { Cart().empty(); Theme().apply() } }\n",
	"App/Sub.swift":        "class Sub: Base { func go() { refresh(); reload(); unknown() } }\n",
	"App/List+Title.swift": "import Models\nextension Models.List { func title() {} }\nextension Order { static func fixture() {} }\n",

	"Packages/Kit/Sources/Style/Order+Name.swift": "import Models\nextension Order { public func label() {} }\n",

	"App/Label.swift": "import Models\nstruct Label2 { func run() { Order().label() } }\n",
	"App/Use.swift":   "import Models\nstruct Use { func run(l: Models.List) { l.title(); wrap(Order.fixture(), x.y.fixture()) } }\n",
	"App/Leaf.swift":  "class Leaf: Sub { func end() { reload() } }\n",
	"App/Other.swift": "struct Other { func unknown() {} }\n",
}

func TestSwiftTypesBindWithinModulesAndImports(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, swiftModules)
	mustScan(t, root)
	got := swiftEdges(t, root)
	for _, want := range []string{
		"calls Screen.body->Order.pay@1.0",
		"calls Screen.all->List@1.0", // written Models.List
		"calls Basket.run->Cart.empty@1.0",
		"calls Basket.run->Theme.apply@1.0", // Models' Theme is not imported
		"calls Sub.go->Base.refresh@1.0",
		"calls Sub.go->Base.reload@1.0",
		"calls Sub.go->Other.unknown@0.3",
		"calls Leaf.end->Base.reload@1.0", // two classes up
		"calls Bar.hide->Tab.close@0.8",
		"calls Use.run->Models.List.title@1.0",
		// A guess at the same method further along the line does not lower it.
		"calls Use.run->Order.fixture@1.0",
		"calls Label2.run->Order.label@1.0", // Style is not imported
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, e := range got {
		if strings.HasPrefix(e, "calls Screen.body->List") || strings.Contains(e, "Lonely.run->") || strings.Contains(e, "->Panel.Color") {
			t.Errorf("bound a type the file cannot see: %q", e)
		}
	}
	if t.Failed() {
		t.Logf("all edges: %q", got)
	}
	for target, want := range map[string]string{
		"Basket.run->Theme.apply": "Packages/Kit/Code/Basket/Cart.swift",
		"Bar.hide->Tab.close":     "App/macos/Tab.swift",
	} {
		src, dst, _ := strings.Cut(target, "->")
		var path string
		if err := openSnapshotDB(t, root).QueryRow(`
			SELECT f.path FROM sense_edges e
			JOIN sense_symbols s ON s.id = e.source_id
			JOIN sense_symbols d ON d.id = e.target_id
			JOIN sense_files f ON f.id = d.file_id
			WHERE e.kind = 'calls' AND s.qualified = ? AND d.qualified = ?`, src, dst).Scan(&path); err != nil {
			t.Errorf("%s: %v", target, err)
		} else if filepath.ToSlash(path) != want {
			t.Errorf("%s bound in %s, want %s", target, path, want)
		}
	}
}

func TestSwiftModulesSurviveSingleFileRescan(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, swiftModules)
	mustScan(t, root)
	want := swiftEdges(t, root)
	for _, path := range []string{"App/Screen.swift", "App/Basket.swift", "App/Sub.swift", "App/Leaf.swift", "App/macos/Window/Bar.swift"} {
		writeFile(t, filepath.Join(root, path), swiftModules[path]+"// edited\n")
		mustScan(t, root)
		if got := swiftEdges(t, root); !slices.Equal(got, want) {
			t.Errorf("after editing %s:\ngot  %q\nwant %q", path, got, want)
		}
	}
}
