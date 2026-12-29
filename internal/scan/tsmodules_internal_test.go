package scan

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/luuuc/sense/internal/resolve"
)

func TestCollectTSModulesReadsTsconfigAndPackages(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		// JSONC: comments, a "/*" inside a string key, a trailing comma.
		"tsconfig.base.json": `{
  // shared settings
  "compilerOptions": {
    "baseUrl": ".", /* repo root */
    "paths": {
      "@/*": ["apps/web/src/*"],
      "@app/util": ["libs/util/src/index.ts"],
    },
  },
}`,
		"apps/web/tsconfig.json":          `{"extends": "../../tsconfig.base.json", "compilerOptions": {"baseUrl": "src", "paths": {"@/*": ["app/*"]}}}`,
		"apps/api/tsconfig.json":          `{"compilerOptions": {"paths": {"~/*": ["./src/*"]}}}`,
		"package.json":                    `{"name": "root", "devDependencies": {"typescript": "^5"}}`,
		"libs/ui/package.json":            `{"name": "@app/ui", "dependencies": {"react": "^18", "@app/util": "workspace:*", "x": "file:../x"}}`,
		"node_modules/react/package.json": `{"name": "react"}`,
		"broken/tsconfig.json":            `{ not json`,
		"broken/package.json":             `{ not json`,
		// Its own `paths` "*" wins over the baseUrl alias.
		"apps/own/tsconfig.json": `{"compilerOptions": {"baseUrl": ".", "paths": {"*": ["lib/*"]}}}`,
		"locked/tsconfig.json":   `{"compilerOptions": {"paths": {"#/*": ["x/*"]}}}`,
	})
	// An unreadable config is skipped, not fatal.
	if err := os.Chmod(filepath.Join(root, "locked/tsconfig.json"), 0); err != nil {
		t.Fatal(err)
	}
	got := modHarness(t, root).collectTSModules()

	// Each alias is scoped to its tsconfig's folder; baseUrl is the `*` alias.
	want := []resolve.TSAlias{
		{Scope: ".", Pattern: "*", Targets: []string{"*"}},
		{Scope: ".", Pattern: "@/*", Targets: []string{"apps/web/src/*"}},
		{Scope: ".", Pattern: "@app/util", Targets: []string{"libs/util/src/index.ts"}},
		{Scope: "apps/api", Pattern: "~/*", Targets: []string{"apps/api/src/*"}},
		{Scope: "apps/own", Pattern: "*", Targets: []string{"apps/own/lib/*"}},
		{Scope: "apps/web", Pattern: "*", Targets: []string{"apps/web/src/*"}},
		{Scope: "apps/web", Pattern: "@/*", Targets: []string{"apps/web/src/app/*"}},
	}
	aliases := append([]resolve.TSAlias(nil), got.Aliases...)
	sort.Slice(aliases, func(i, j int) bool {
		if aliases[i].Scope != aliases[j].Scope {
			return aliases[i].Scope < aliases[j].Scope
		}
		return aliases[i].Pattern < aliases[j].Pattern
	})
	if !reflect.DeepEqual(aliases, want) {
		t.Errorf("aliases =\n%v\nwant\n%v", aliases, want)
	}
	if !reflect.DeepEqual(got.Packages, map[string]string{"root": ".", "@app/ui": "libs/ui"}) {
		t.Errorf("packages = %v", got.Packages)
	}
	if !reflect.DeepEqual(got.Dependencies, map[string]bool{"typescript": true, "react": true}) {
		t.Errorf("dependencies = %v (workspace/file deps and node_modules must not count)", got.Dependencies)
	}
}

func TestStripJSONCKeepsStrings(t *testing.T) {
	t.Parallel()
	in := `{"a": "x // not a comment", "b": "/* nor this */", /* c */ "d": [1, 2,], // e
}`
	want := `{"a": "x // not a comment", "b": "/* nor this */",  "d": [1, 2] 
}`
	if got := string(stripJSONC([]byte(in))); got != want {
		t.Errorf("stripJSONC =\n%s\nwant\n%s", got, want)
	}
}

func TestStripJSONCEdgeCases(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		`{"a": "say \"hi\" // still a string"}`: `{"a": "say \"hi\" // still a string"}`,
		`{"a": 1} /* never closed`:              `{"a": 1} `,
		`[1, /* never closed`:                   `[1, `,
		`[1,`:                                   `[1,`,
		`"unterminated`:                         `"unterminated`,
		`{"a": 1} // no newline after`:          `{"a": 1} `,
		`[4/2]`:                                 `[4/2]`,
	}
	for in, want := range cases {
		if got := string(stripJSONC([]byte(in))); got != want {
			t.Errorf("stripJSONC(%q) = %q, want %q", in, got, want)
		}
	}
}
