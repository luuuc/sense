package scan_test

import (
	"slices"
	"strings"
	"testing"
)

// The pitch's OrderList, spread the way an app spreads it: the views, the
// models they are handed through the environment, and the root that puts
// them there each in a file of their own.
var swiftUIApp = map[string]string{
	"App/OrderList.swift": `import SwiftUI
struct OrderList: View {
    @StateObject private var model = OrdersModel()
    @EnvironmentObject var session: Session
    @Environment(Theme.self) private var theme
    @Environment(\.printer) private var printer
    @Environment(\.isCompact) private var isCompact
    @Environment(\.dismiss) private var dismiss
    var body: some View {
        List(model.orders) { OrderRow(order: $0) }
            .navigationDestination(for: Order.self) { OrderDetail(order: $0) }
            .sheet(isPresented: $shown) { if ready { Receipt() } }
            .toolbar { NavigationLink(destination: Settings()) { Badge() } }
            .onAppear { theme.apply(); session.touch() }
    }
}
`,
	"App/Views.swift": `import SwiftUI
struct OrderRow: View { let order: Order; var body: some View { Text("") } }
struct OrderDetail: View { let order: Order; var body: some View { Text("") } }
struct Receipt: View { var body: some View { Text("") } }
struct Settings: View { var body: some View { Text("") } }
struct Badge: View { var body: some View { Text("") } }
`,
	"App/Models.swift": `struct Order {}
class OrdersModel { var orders: [Order] = [] }
class Session { func touch() {} }
class Theme { func apply() {} }
class Printer {}
class Services { let session = Session() }
extension EnvironmentValues {
    var printer: Printer { get { self[Key.self] } set { self[Key.self] = newValue } }
    @Entry var isCompact: Bool = false
}
`,
	"App/Root.swift": `import SwiftUI
struct Root: View {
    @State private var theme = Theme()
    let services: Services
    var body: some View {
        OrderList()
            .environment(theme)
            .environmentObject(services.session)
            .environment(\.printer, office)
            .environment(\.isCompact, true)
    }
}
`,
}

// `let title = Localized("a")` calls a function however it is spelled: only a
// type can be held.
func TestSwiftHoldsOnlyTypes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"App/Localized.swift": "func Localized(_ key: String) -> String { key }\nstruct Store {}\n",
		"App/Screen.swift":    "struct Screen {\n    let title = Localized(\"a\")\n    let store = Store()\n}\n",
	})
	mustScan(t, root)
	got := swiftEdges(t, root)
	if slices.ContainsFunc(got, func(e string) bool { return strings.HasPrefix(e, "composes Screen->Localized") }) {
		t.Errorf("a type holds a function: %q", got)
	}
	for _, want := range []string{"calls Screen->Localized@1.0", "composes Screen->Store@1.0"} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
}

func TestSwiftUILinksAcrossFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, swiftUIApp)
	mustScan(t, root)
	got := swiftEdges(t, root)
	for _, want := range []string{
		// The view holds what its wrappers hand it.
		"composes OrderList->OrdersModel@1.0",
		"composes OrderList->Session@1.0",
		"composes OrderList->Theme@1.0",
		"references OrderList->EnvironmentValues.printer@1.0",
		"references OrderList->EnvironmentValues.isCompact@1.0",
		"calls OrderList.body->Theme.apply@1.0",
		"calls OrderList.body->Session.touch@1.0",
		// It renders what its builders construct, however deep.
		"calls OrderList.body->OrderRow@1.0",
		"calls OrderList.body->OrderDetail@1.0",
		"calls OrderList.body->Receipt@1.0",
		"calls OrderList.body->Settings@1.0",
		"calls OrderList.body->Badge@1.0",
		// The root puts them in the environment.
		"calls Root.body->OrderList@1.0",
		"references Root.body->Theme@1.0",
		"references Root.body->Session@1.0",
		"references Root.body->EnvironmentValues.printer@1.0",
		"references Root.body->EnvironmentValues.isCompact@1.0",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, e := range got {
		if strings.Contains(e, "dismiss") {
			t.Errorf("bound SwiftUI's own value: %q", e)
		}
	}
	if t.Failed() {
		t.Logf("all edges: %q", got)
	}
}
