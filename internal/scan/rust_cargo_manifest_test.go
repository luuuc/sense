package scan

import (
	"reflect"
	"testing"
)

func TestReadCargoManifest(t *testing.T) {
	t.Parallel()
	m := readCargoManifest([]byte(`
[package]
name = "my-app"

[lib]
name = "my_core"
path = "src/lib.rs"

[dependencies]
serde = "1"
tokio = { version = "1", features = ["rt"] }
shared = { path = "../shared" }

[dependencies.local-tools]
version = "0.1"
path = "tools"

[dependencies.reqwest]
version = "0.12"

[target.'cfg(unix)'.dependencies]
nix = "0.29"

[workspace.dependencies]
axum = "0.8"
`))
	if m.name != "my_core" {
		t.Errorf("name = %q, want the [lib] name my_core", m.name)
	}
	want := map[string]string{
		"serde": "", "tokio": "", "shared": "../shared", "local_tools": "tools",
		"reqwest": "", "nix": "", "axum": "",
	}
	if !reflect.DeepEqual(m.deps, want) {
		t.Errorf("deps = %v\nwant %v", m.deps, want)
	}
	if got := readCargoManifest([]byte("[workspace]\nmembers = [\"a\"]\n")); got.name != "" {
		t.Errorf("a workspace-only manifest names no crate, got %q", got.name)
	}
}
