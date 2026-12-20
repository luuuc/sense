package scan

import (
	"bufio"
	"bytes"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/luuuc/sense/internal/resolve"
)

// collectRustCrates reads every Cargo.toml for the Rust use-path lane
// (resolve/rust.go): each crate's name as code writes it, and the dependency
// names declared from outside the repo, the lane's proof that a path is
// external. A dependency some manifest declares with a `path` is in the repo
// under that name, so it never counts as outside.
func (h *harness) collectRustCrates() ([]resolve.RustCrate, map[string]bool) {
	var crates []resolve.RustCrate
	outside, inRepo := map[string]bool{}, map[string]bool{}
	for _, rel := range h.walkConfigFiles(func(name string) bool { return name == "Cargo.toml" }) {
		data, err := os.ReadFile(filepath.Join(h.root, rel))
		if err != nil {
			continue
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		m := readCargoManifest(data)
		if m.name != "" {
			crates = append(crates, resolve.RustCrate{Name: m.name, Dir: dir})
		}
		for dep, depPath := range m.deps {
			if depPath == "" {
				outside[dep] = true
				continue
			}
			// `engine = { package = "engine-impl", path = "../engine" }`:
			// code in this crate writes engine:: for the crate at that path.
			inRepo[dep] = true
			crates = append(crates, resolve.RustCrate{Name: dep, Dir: path.Join(dir, depPath)})
		}
	}
	for dep := range inRepo {
		delete(outside, dep)
	}
	return crates, outside
}

// cargoManifest is what the lane needs from one Cargo.toml: the crate's name
// in code, and each declared dependency with its `path` ("" for one from
// outside the repo).
type cargoManifest struct {
	name string
	deps map[string]string
}

// cargoPath reads the `path = "..."` of an inline dependency spec.
var cargoPath = regexp.MustCompile(`\bpath\s*=\s*"([^"]*)"`)

// readCargoManifest reads a manifest line by line. The crate name is
// [lib] name when set, else [package] name, with dashes as underscores.
// Dependencies come from any table whose name ends in "dependencies" (target
// and workspace ones included), as `key = spec` lines or as
// [dependencies.key] tables.
func readCargoManifest(data []byte) cargoManifest {
	m := cargoManifest{deps: map[string]string{}}
	var pkgName, libName, section, tableDep string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			section = strings.Trim(line, "[] ")
			tableDep = depTableKey(section)
			if tableDep != "" {
				m.deps[cargoIdent(tableDep)] = ""
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		switch {
		case tableDep != "":
			if key == "path" {
				m.deps[cargoIdent(tableDep)] = unquote(value)
			}
		case strings.HasSuffix(section, "dependencies"):
			m.deps[cargoIdent(key)] = ""
			if sub := cargoPath.FindStringSubmatch(value); sub != nil {
				m.deps[cargoIdent(key)] = sub[1]
			}
		case section == "package" && key == "name":
			pkgName = unquote(value)
		case section == "lib" && key == "name":
			libName = unquote(value)
		}
	}
	m.name = cargoIdent(pkgName)
	if libName != "" {
		m.name = cargoIdent(libName)
	}
	return m
}

// depTableKey returns the dependency a `[dependencies.key]` table header
// names, or "".
func depTableKey(section string) string {
	i := strings.LastIndex(section, "dependencies.")
	if i < 0 {
		return ""
	}
	return section[i+len("dependencies."):]
}

func unquote(v string) string { return strings.Trim(v, `"'`) }

// cargoIdent is a crate or dependency name as Rust code writes it.
func cargoIdent(name string) string { return strings.ReplaceAll(unquote(name), "-", "_") }
