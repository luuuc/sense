package conventions

import (
	"slices"
	"strings"
	"testing"
)

// swiftFixture is an app whose protocols are adopted by structs, enums and
// other protocols, with mocks in a test target.
func swiftFixture() (symbols []symbolRow, edges []edgeRow, byID map[int64]symbolRow, paths map[int64]string) {
	paths = map[int64]string{1: "App/Action.swift", 2: "App/Kinds.swift", 3: "App/Views.swift", 4: "AppTests/Mocks/MockStore.swift"}
	add := func(id, file int64, name, kind string) {
		symbols = append(symbols, symbolRow{id: id, fileID: file, name: name, qualified: name, kind: kind})
	}
	add(1, 1, "Action", "interface")
	add(2, 1, "Theme", "class")
	for i, name := range []string{"A", "B", "C"} {
		n := int64(i)
		add(10+n, 2, "Enum"+name, "type")
		add(20+n, 2, "Struct"+name, "class")
		add(30+n, 2, "Proto"+name, "interface")
		add(40+n, 4, "Mock"+name, "class")
		for _, from := range []int64{10, 20, 30, 40} {
			edges = append(edges, edgeRow{sourceID: from + n, targetID: 1, kind: "inherits"})
		}
		edges = append(edges, edgeRow{sourceID: 20 + n, targetID: 2, kind: "composes"},
			edgeRow{sourceID: 10 + n, targetID: 2, kind: "composes"}, edgeRow{sourceID: 40 + n, targetID: 2, kind: "composes"})
	}
	return symbols, edges, indexSymbols(symbols), paths
}

func descriptions(cs []Convention) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Description)
	}
	slices.Sort(out)
	return out
}

// Adopting a protocol is conforming, not extending a base class. The
// interface-contract row already lists the structs and classes that do.
func TestSwiftConformanceIsNotInheritance(t *testing.T) {
	symbols, edges, byID, paths := swiftFixture()
	got := descriptions(detectInheritance(symbols, edges, byID, paths))
	want := []string{
		"3 protocols refine Action (ProtoA, ProtoB, ProtoC)",
		"3 types conform to Action (EnumA, EnumB, EnumC)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	contract := descriptions(detectGoInterfaces(symbols, edges, byID, paths))
	if len(contract) != 1 || !strings.Contains(contract[0], "3 types implement Action (StructA, StructB, StructC)") {
		t.Errorf("contract row counts the test target's mocks, or misses a struct: %q", contract)
	}
}

// Subclassing a class is still inheritance, in the usual words.
func TestSwiftSubclassesExtendTheirBase(t *testing.T) {
	symbols, edges, byID, paths := swiftFixture()
	for i := range edges {
		edges[i].targetID = 2
	}
	if got := descriptions(detectInheritance(symbols, edges, byID, paths)); !slices.ContainsFunc(got, func(d string) bool {
		return strings.Contains(d, "extend Theme as a base class")
	}) {
		t.Errorf("got %q", got)
	}
}

// A Swift type holds what its properties and cases are typed as.
func TestSwiftCompositionIsHolding(t *testing.T) {
	symbols, edges, byID, paths := swiftFixture()
	got := descriptions(detectComposition(symbols, edges, byID, paths))
	want := []string{
		"3 structs and classes hold Theme (StructA, StructB, StructC)",
		"3 types hold Theme (EnumA, EnumB, EnumC)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Another language's test associations must not hide the Swift test files.
func TestSwiftTestFilesAreCountedBesideAnotherLanguages(t *testing.T) {
	paths := map[int64]string{
		1: "fastlane/a_test.rb", 2: "AppTests/ATests.swift", 3: "AppTests/BTests.swift",
		4: "AppTests/CTests.swift", 5: "AppTests/Mocks/MockStore.swift", 6: "App/Cart.swift", 7: "web/x.test.ts",
	}
	edges := []edgeRow{{sourceID: 1, targetID: 2, kind: "tests"}}
	byID := map[int64]symbolRow{1: {id: 1, fileID: 1}}
	got := collectTestFileIDs(edges, paths, byID)
	for id, want := range map[int64]bool{1: true, 2: true, 5: true, 6: false, 7: false} {
		if _, ok := got[id]; ok != want {
			t.Errorf("%s counted = %v, want %v", paths[id], ok, want)
		}
	}
}

func TestSwiftUIViews(t *testing.T) {
	paths := map[int64]string{1: "App/Views.swift", 2: "AppTests/V.swift", 3: "web/view.js"}
	var symbols []symbolRow
	add := func(id, file int64, name, kind string, parent int64) {
		s := symbolRow{id: id, fileID: file, name: name, kind: kind}
		if parent != 0 {
			s.parentID = &parent
		}
		symbols = append(symbols, s)
	}
	for i, name := range []string{"CartView", "OrderView", "RowView"} {
		add(int64(10+i), 1, name, "class", 0)
		add(int64(20+i), 1, "body", "method", int64(10+i))
	}
	add(30, 1, "Cart", "class", 0)
	add(31, 2, "FakeView", "class", 0)
	add(32, 2, "body", "method", 31)
	add(33, 3, "Request", "class", 0)
	add(34, 3, "body", "method", 33)
	add(35, 1, "body", "function", 0)

	got := descriptions(detectSwiftUIViews(symbols, nil, indexSymbols(symbols), paths))
	if want := []string{"SwiftUI: 3 of 4 structs and classes declare a `body` (CartView, OrderView, RowView)"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if few := detectSwiftUIViews(symbols[:4], nil, indexSymbols(symbols), paths); len(few) != 0 {
		t.Errorf("two views are below the floor: %+v", few)
	}
}
