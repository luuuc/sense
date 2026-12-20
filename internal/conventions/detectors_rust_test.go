package conventions

import (
	"strings"
	"testing"
)

// Rust has no mixins: a struct or enum holds the type, and an Axum handler
// takes it as injected state.
func TestRustCompositionWording(t *testing.T) {
	appState := symbolRow{id: 1, fileID: 10, name: "AppState", kind: "class"}
	paths := map[int64]string{10: "src/app.rs"}
	got := compositionDescription(appState, "function", 3, "AppState", "a, b, c", paths)
	if got != "3 handlers take AppState as injected state (axum State/Extension) (a, b, c)" {
		t.Errorf("handler wording: %q", got)
	}
	got = compositionDescription(appState, "class", 2, "AppState", "X, Y", paths)
	if got != "2 structs and enums hold AppState (X, Y)" {
		t.Errorf("holder wording: %q", got)
	}
}

// A Rust trait implementation is the interface-contract row's fact; the
// inheritance detector must not restate it as "extend ... as a base class".
func TestRustTraitImplsAreNotInheritance(t *testing.T) {
	symbols := []symbolRow{
		{id: 1, fileID: 10, name: "MediaProvider", qualified: "MediaProvider", kind: "interface"},
		{id: 2, fileID: 11, name: "A", qualified: "A", kind: "class"},
		{id: 3, fileID: 12, name: "B", qualified: "B", kind: "class"},
		{id: 4, fileID: 13, name: "C", qualified: "C", kind: "class"},
	}
	byID := map[int64]symbolRow{}
	for _, s := range symbols {
		byID[s.id] = s
	}
	paths := map[int64]string{10: "src/traits.rs", 11: "src/a.rs", 12: "src/b.rs", 13: "src/c.rs"}
	edges := []edgeRow{
		{sourceID: 2, targetID: 1, kind: "inherits"},
		{sourceID: 3, targetID: 1, kind: "inherits"},
		{sourceID: 4, targetID: 1, kind: "inherits"},
	}
	if out := detectInheritance(symbols, edges, byID, paths); len(out) != 0 {
		t.Errorf("trait impls reported as inheritance: %+v", out)
	}
}

// The usual Rust unit test sits in a `mod tests` inside the file it tests.
func TestRustInlineTestModules(t *testing.T) {
	symbols := []symbolRow{
		{id: 1, fileID: 10, name: "tests", kind: "module"},
		{id: 2, fileID: 11, name: "tests", kind: "module"},
		{id: 3, fileID: 12, name: "tests", kind: "module"},
		{id: 4, fileID: 13, name: "run", kind: "function"},
		{id: 5, fileID: 14, name: "tests", kind: "module"}, // a Go file: not counted
		{id: 6, fileID: 15, name: "helpers", kind: "module"},
	}
	paths := map[int64]string{
		10: "src/a.rs", 11: "src/b.rs", 12: "src/c.rs", 13: "src/d.rs",
		14: "pkg/x.go", 15: "src/e.rs", 16: "tests/it.rs",
	}
	out := detectRustInlineTests(symbols, nil, nil, paths)
	if len(out) != 1 {
		t.Fatalf("want one testing row, got %+v", out)
	}
	if out[0].Category != CategoryTesting || out[0].Instances != 3 || out[0].Total != 5 {
		t.Errorf("row = %+v, want 3 of 5 source files", out[0])
	}
	if !strings.HasPrefix(out[0].Description, "Unit tests sit in an inline `mod tests` beside the code: 3 of 5 Rust source files") {
		t.Errorf("description: %q", out[0].Description)
	}
	few := detectRustInlineTests(symbols[:2], nil, nil, paths)
	if len(few) != 0 {
		t.Errorf("two files are below the instance floor: %+v", few)
	}
}
