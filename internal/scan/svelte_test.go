package scan_test

import (
	"slices"
	"testing"
)

// fileLinks lists what the symbols of a file reach: "calls lib/items.ts save 1".
func fileLinks(t *testing.T, root, file string) []string {
	t.Helper()
	rows, err := openSnapshotDB(t, root).Query(`
		SELECT DISTINCT s.qualified || ' ' || e.kind || ' ' || g.path || ' ' || d.qualified || ' ' || e.confidence
		FROM sense_edges e
		JOIN sense_symbols s ON s.id = e.source_id JOIN sense_files f ON f.id = s.file_id
		JOIN sense_symbols d ON d.id = e.target_id JOIN sense_files g ON g.id = d.file_id
		WHERE f.path = ? AND e.kind IN ('calls', 'references', 'inherits') ORDER BY 1`, file)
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

const sveltePage = `<script lang="ts">
	import Anything, { size } from '$lib/Card.svelte';
	import { Button, Toast } from '$lib/ui';
	import { counter } from '$lib/counter.svelte';
	import { save } from '$lib/items';
</script>

<Anything {size} on:click={save} />
<Button />
<Toast />
{$counter}
`

// From a page through the generated $lib alias, a renamed default import, a
// barrel and a rune module, and the same again when the page alone changes.
func TestSveltePageReachesWhatItImports(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	page := "web/src/routes/+page.svelte"
	writeTree(t, root, map[string]string{
		"web/package.json":              `{"devDependencies": {"svelte": "5", "@sveltejs/kit": "2"}}`,
		"web/src/lib/Card.svelte":       "<script context=\"module\">export const size = 1</script>\n<script>const save = () => {}</script>\n<p on:click={save}>",
		"web/src/lib/ui/index.ts":       "export * from './Star.svelte'\nexport { default as Button } from './Button.svelte'\nexport { default as Toast } from './Toast.svelte'\n",
		"web/src/lib/ui/Star.svelte":    "<p>",
		"web/src/lib/ui/Button.svelte":  "<p>",
		"web/src/lib/ui/Toast.svelte":   "<p>",
		"web/src/lib/Error.svelte":      "<p>",
		"web/src/lib/counter.svelte.ts": "export const counter = 0\n",
		"web/src/lib/items.ts":          "export class Missing extends Error {}\nexport const save = () => store()\nfunction store() { Users.find() }\n",
		"web/src/lib/Users.svelte":      "<script>function find() {}</script>{find()}",
		page:                            sveltePage,
	})
	want := []string{
		"+page calls web/src/lib/Card.svelte Card 1",
		"+page calls web/src/lib/items.ts save 1",
		"+page calls web/src/lib/ui/Button.svelte Button 1",
		"+page calls web/src/lib/ui/Toast.svelte Toast 1",
		"+page references web/src/lib/Card.svelte Card.size 1",
		"+page references web/src/lib/counter.svelte.ts counter 1",
	}
	mustScan(t, root)
	check := func(file string, want ...string) {
		t.Helper()
		var got []string
		for _, l := range fileLinks(t, root, file) {
			got = append(got, trimZero(l))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s reaches\n%q\nwant\n%q", file, got, want)
		}
	}
	check(page, want...)
	// A component is no target for a bare name: neither the built-in Error nor
	// a receiver called Users means one.
	check("web/src/lib/items.ts", "save calls web/src/lib/items.ts store 1")
	check("web/src/lib/Card.svelte", "Card calls web/src/lib/Card.svelte Card.save 1")

	writeTree(t, root, map[string]string{page: sveltePage + "<!-- changed -->\n"})
	mustScan(t, root)
	check(page, want...)
	writeTree(t, root, map[string]string{"web/src/lib/ui/Button.svelte": "<b>"})
	mustScan(t, root)
	check(page, want...)
}

// trimZero writes a confidence of 1.0 as 1.
func trimZero(s string) string {
	if n := len(s); n > 2 && s[n-2:] == ".0" {
		return s[:n-2]
	}
	return s
}
