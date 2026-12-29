package scan

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/ignore"
)

// Only a target's own arguments place it: its dependency list names other
// targets, and a package dependency has a path too.
func TestSwiftTargetPaths(t *testing.T) {
	t.Parallel()
	got := swiftTargetPaths(`let package = Package(
    name: "Kit",
    dependencies: [.package(name: "Models", path: "../Models")],
    targets: [
        .target(name: "Plain", dependencies: [.product(name: "Models", package: "Models")]),
        .target(name: "Cart", dependencies: [.target(name: "Plain")], path: "Code/Basket/"),
        .testTarget(name: "CartTests", dependencies: ["Cart"], path: "Checks"),
        .binaryTarget(name: "Unclosed", path: "Bin"`)
	want := map[string]string{"Code/Basket": "Cart", "Checks": "CartTests", "Bin": "Unclosed"}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestCollectSwiftPackagesSkipsAnUnreadableManifest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "Package.swift"), nil, 0o000); err != nil {
		t.Fatal(err)
	}
	matcher, err := ignore.Build(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{ctx: t.Context(), root: root, matcher: matcher}
	if got := h.collectSwiftPackages(); len(got) != 0 {
		t.Errorf("got %v, want none", got)
	}
}
