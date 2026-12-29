package scan_test

import (
	"slices"
	"testing"
)

const vuePage = `<script setup lang="ts">
import Anything, { size } from '@/Card.vue';
import { MkButton } from '@/ui';
import { save } from '@/items';
</script>
<template>
	<Anything :size="size" @click="save" />
	<mk-button /><MkIcon /><mk-lazy /><MkTwice /><MkGone />
</template>
`

// From a page through an alias, a renamed default import, a barrel and the
// app's own registrations, and the same again when either side changes alone.
func TestVuePageReachesWhatItImportsOrTheAppRegisters(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const page, app = "src/pages/index.vue", `import { createApp } from 'vue'
import MkIcon from './MkIcon.vue'
import A from './A.vue'
import { MkButton } from './ui'
const app = createApp(MkIcon)
app.component('MkIcon', MkIcon)
app.component('mk-lazy', defineAsyncComponent(() => import('./MkLazy.vue')))
app.component('MkTwice', A)
for (const [name, c] of all) app.component(name, c)
app.component('MkGone', all.gone)
app.component('MkGone')
`
	writeTree(t, root, map[string]string{
		"package.json":        `{"dependencies": {"vue": "3"}}`,
		"tsconfig.json":       `{"compilerOptions": {"paths": {"@/*": ["./src/*"]}}}`,
		"src/Card.vue":        "<script>export const size = 1</script>\n<script setup>const save = () => {}</script>\n<template><p @click=\"save\" /></template>",
		"src/ui/index.ts":     "export { default as MkButton } from './MkButton.vue'\n",
		"src/ui/MkButton.vue": "<template><p /></template>",
		"src/MkIcon.vue":      "<template><p /></template>",
		"src/MkLazy.vue":      "<template><p /></template>",
		"src/A.vue":           "<template><p /></template>",
		"src/items.ts":        "export const save = () => 1\n",
		"src/app.ts":          app,
		"src/other.ts":        "import A from './A.vue'\nexport const install = (app) => app.component('MkTwice', A)\n",
		page:                  vuePage,
	})
	want := []string{
		"index calls src/Card.vue Card 1",
		"index calls src/app.ts vue-component:MkIcon 1",
		"index calls src/app.ts vue-component:MkLazy 1",
		"index calls src/items.ts save 1",
		"index calls src/ui/MkButton.vue MkButton 1",
		"index references src/Card.vue Card.size 1",
	}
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
	mustScan(t, root)
	check(page, want...)
	check("src/app.ts",
		"app references src/MkIcon.vue MkIcon 1",
		"vue-component:MkIcon calls src/MkIcon.vue MkIcon 1",
		"vue-component:MkLazy references src/MkLazy.vue MkLazy 1",
		"vue-component:MkTwice calls src/A.vue A 1")

	writeTree(t, root, map[string]string{page: vuePage + "<!-- changed -->\n"})
	mustScan(t, root)
	check(page, want...)
	writeTree(t, root, map[string]string{"src/app.ts": app + "// changed\n"})
	mustScan(t, root)
	check(page, want...)
}

func TestATestBesideAVueFileTestsIt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"src/Card.vue":     "<template><p /></template>",
		"src/Card.test.ts": "export const mounted = 1\n",
	})
	mustScan(t, root)
	var target string
	if err := openSnapshotDB(t, root).QueryRow(`
		SELECT d.qualified FROM sense_edges e JOIN sense_symbols d ON d.id = e.target_id
		WHERE e.kind = 'tests'`).Scan(&target); err != nil || target != "Card" {
		t.Errorf("the test tests %q (%v), want Card", target, err)
	}
}
