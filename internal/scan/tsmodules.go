package scan

// tsmodules.go collects the TS/JS module table for the resolver's import-path
// lane (resolve/typescript.go): tsconfig `paths` and `baseUrl`, workspace
// package names, and declared npm dependencies. Like the go.mod table it is
// read from DISK at resolve time with collectPaths' skip rules, so
// node_modules, dot-dirs and ignored fixtures never enter it. A file that
// fails to parse is skipped: a smaller table only means more specifiers fall
// back to the name-keyed lanes, the sound direction.

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/luuuc/sense/internal/resolve"
)

type tsconfigFile struct {
	CompilerOptions struct {
		BaseURL *string             `json:"baseUrl"`
		Paths   map[string][]string `json:"paths"`
	} `json:"compilerOptions"`
}

type packageJSONFile struct {
	Name                 string            `json:"name"`
	Dependencies         map[string]string `json:"dependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	PeerDependencies     map[string]string `json:"peerDependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
}

// collectTSModules reads every tsconfig*.json and package.json under the root.
// Each tsconfig's aliases are scoped to its folder, so two apps that each map
// `@/*` stay apart; `extends` chains are not followed, since a parent config's
// aliases already apply to every folder below it.
func (h *harness) collectTSModules() resolve.TSModules {
	m := resolve.TSModules{Packages: map[string]string{}, Dependencies: map[string]bool{}}
	seen := map[[2]string]bool{}
	var kits []string
	for _, rel := range h.walkConfigFiles(isTSModuleFile) {
		data, err := os.ReadFile(filepath.Join(h.root, rel))
		if err != nil {
			continue
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		if filepath.Base(rel) == "package.json" {
			if addPackage(&m, dir, data) {
				kits = append(kits, dir)
			}
		} else {
			addTsconfig(&m, seen, dir, data)
		}
	}
	for _, dir := range kits {
		addAlias(&m, seen, dir, "$lib", dir, []string{"src/lib"})
		addAlias(&m, seen, dir, "$lib/*", dir, []string{"src/lib/*"})
	}
	return m
}

func isTSModuleFile(name string) bool {
	return name == "package.json" || (strings.HasPrefix(name, "tsconfig") && strings.HasSuffix(name, ".json"))
}

// addTsconfig adds one tsconfig's paths and baseUrl, scoped to its folder.
// Path targets are relative to baseUrl when set, else to the tsconfig's own
// folder; baseUrl itself becomes the alias `*` -> `<baseUrl>/*`. Two configs
// in one folder (tsconfig.json, tsconfig.app.json) declaring the same pattern
// keep the first read.
func addTsconfig(m *resolve.TSModules, seen map[[2]string]bool, dir string, data []byte) {
	var cfg tsconfigFile
	if json.Unmarshal(stripJSONC(data), &cfg) != nil {
		return
	}
	base := dir
	if b := cfg.CompilerOptions.BaseURL; b != nil {
		base = path.Join(dir, *b)
	}
	for pattern, targets := range cfg.CompilerOptions.Paths {
		addAlias(m, seen, dir, pattern, base, targets)
	}
	if cfg.CompilerOptions.BaseURL != nil {
		addAlias(m, seen, dir, "*", base, []string{"*"}) // a `paths` "*" of its own wins
	}
}

// addAlias appends one scoped alias with its targets joined onto base, unless
// the folder already declared that pattern.
func addAlias(m *resolve.TSModules, seen map[[2]string]bool, dir, pattern, base string, targets []string) {
	if seen[[2]string{dir, pattern}] {
		return
	}
	seen[[2]string{dir, pattern}] = true
	alias := resolve.TSAlias{Scope: dir, Pattern: pattern}
	for _, t := range targets {
		alias.Targets = append(alias.Targets, path.Join(base, t))
	}
	m.Aliases = append(m.Aliases, alias)
}

// addPackage records a package.json's name as a workspace package and its npm
// dependencies. A workspace:, file: or link: dependency points inside the
// repo, so it is no proof of an external module. kit reports a SvelteKit
// app, whose `$lib` is src/lib unless a checked-in tsconfig says otherwise: the
// one SvelteKit writes is generated.
func addPackage(m *resolve.TSModules, dir string, data []byte) (kit bool) {
	var pkg packageJSONFile
	if json.Unmarshal(data, &pkg) != nil {
		return false
	}
	if pkg.Name != "" {
		m.Packages[pkg.Name] = dir
	}
	for _, deps := range []map[string]string{pkg.Dependencies, pkg.DevDependencies, pkg.PeerDependencies, pkg.OptionalDependencies} {
		for name, version := range deps {
			if !strings.HasPrefix(version, "workspace:") && !strings.HasPrefix(version, "file:") && !strings.HasPrefix(version, "link:") {
				m.Dependencies[name] = true
			}
			kit = kit || name == "@sveltejs/kit"
		}
	}
	return kit
}

// stripJSONC turns tsconfig's JSON-with-comments into JSON: it drops // and
// /* */ comments outside strings and a comma that closes an object or array.
func stripJSONC(data []byte) []byte {
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); {
		if next, ok := skipComment(data, i); ok {
			i = next
			continue
		}
		switch c := data[i]; {
		case c == '"':
			end := stringEnd(data, i)
			out = append(out, data[i:end]...)
			i = end
			continue
		case c == ',' && closesNext(data, i+1):
		default:
			out = append(out, c)
		}
		i++
	}
	return out
}

// skipComment returns the index just past a // or /* */ comment starting at
// i (the end of data for an unterminated one), or false when none starts there.
func skipComment(data []byte, i int) (int, bool) {
	if i+1 >= len(data) || data[i] != '/' {
		return i, false
	}
	switch data[i+1] {
	case '/':
		end := strings.IndexByte(string(data[i:]), '\n')
		if end < 0 {
			return len(data), true
		}
		return i + end, true
	case '*':
		end := strings.Index(string(data[i+2:]), "*/")
		if end < 0 {
			return len(data), true
		}
		return i + end + 4, true
	}
	return i, false
}

// stringEnd returns the index just past the JSON string starting at i.
func stringEnd(data []byte, i int) int {
	for j := i + 1; j < len(data); j++ {
		switch data[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return len(data)
}

// closesNext reports whether the next significant byte from i closes an object
// or array, skipping whitespace and comments.
func closesNext(data []byte, i int) bool {
	for i < len(data) {
		if next, ok := skipComment(data, i); ok {
			i = next
			continue
		}
		switch data[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return data[i] == '}' || data[i] == ']'
		}
	}
	return false
}
