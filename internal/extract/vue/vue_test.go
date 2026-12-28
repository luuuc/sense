package vue

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/extract"
)

type recorder struct {
	symbols []extract.EmittedSymbol
	edges   []extract.EmittedEdge
	left    int // emits to accept before failing, or -1
}

var errFull = errors.New("full")

func (r *recorder) take() error {
	if r.left == 0 {
		return errFull
	}
	r.left--
	return nil
}

func (r *recorder) Symbol(s extract.EmittedSymbol) error {
	r.symbols = append(r.symbols, s)
	return r.take()
}

func (r *recorder) Edge(e extract.EmittedEdge) error {
	r.edges = append(r.edges, e)
	return r.take()
}

func (r *recorder) MentionName(string) error { return r.take() }

func read(t *testing.T, file, src string) *recorder {
	t.Helper()
	r := &recorder{left: -1}
	if err := (Extractor{}).Extract(nil, []byte(src), file, r); err != nil {
		t.Fatal(err)
	}
	return r
}

// from lists what a symbol reaches: "calls format:12".
func (r *recorder) from(source string) []string {
	var out []string
	for _, e := range r.edges {
		if e.SourceQualified == source && e.Kind != "imports" {
			out = append(out, fmt.Sprintf("%s %s:%d", e.Kind, e.TargetQualified, *e.Line))
		}
	}
	slices.Sort(out)
	return out
}

func want(t *testing.T, r *recorder, source string, targets ...string) {
	t.Helper()
	slices.Sort(targets)
	if got := r.from(source); !slices.Equal(got, targets) {
		t.Errorf("%s reaches %q, want %q", source, got, targets)
	}
}

const imports = `<script setup lang="ts">
import { a, b, c, d } from './lib';
import MkCard from './MkCard.vue';
`

func TestTemplateReachesWhatTheScriptImports(t *testing.T) {
	for template, targets := range map[string][]string{
		`<MkCard />`:                                {"calls MkCard:5"},
		`<mk-card></mk-card>`:                       {"calls MkCard:5"},
		`<button @click="a">`:                       {"calls a:5"},
		`<button v-on:click.prevent="a">`:           {"calls a:5"},
		`<MkCard :onSave="a" />`:                    {"calls MkCard:5", "references a:5"},
		`<button @click="() => a(b)">`:              {"calls a:5", "references b:5"},
		`<button @click="a(); b($event)">`:          {"calls a:5", "calls b:5"},
		`<p :title="a(1)" v-bind:id="b" title="c">`: {"calls a:5", "references b:5"},
		`<p :class="{ on: a(1), off: b }">`:         {"calls a:5", "references b:5"},
		`{{ a(1) }} and {{b}} {c}`:                  {"calls a:5", "references b:5"},
		`<li v-for="(a, i) in b(1)">{{ c }}</li>`:   {"calls b:5", "references c:5"},
		`<li v-for="a">`:                            nil,
		`<p v-if="a()" /><p v-else-if="b" />`:       {"calls a:5", "references b:5"},
		`<MkCard v-model:open.lazy="a" v-bind="b">`: {"calls MkCard:5", "references a:5", "references b:5"},
		`<p :a :b.sync :size="">`:                   {"references a:5", "references b:5"},
		`<MkCard v-slot="a" #item="{ b }" />`:       {"calls MkCard:5"},
		`<component :is="MkCard" />`:                {"references MkCard:5"},
		`<my-chart /><MyChart />`:                   {"calls vue-component:MyChart:5"},
		`<!-- {{ a }} --><style>{{a}}`:              nil,
		`<p :[a]="b(1)" @[c]="d" />`:                {"calls b:5", "calls d:5", "references a:5", "references c:5"},
		`<p ref="a" class="b" />`:                   {"references a:5"},
		`<style>p { gap: v-bind(a); top: v-bind("b + 'px'"); left: v-bind('c') }</style>`: {"references a:5", "references b:5", "references c:5"},
	} {
		t.Run(template, func(t *testing.T) {
			want(t, read(t, "src/Page.vue", imports+"</script>\n"+template), "Page", targets...)
		})
	}
}

func TestScriptBelongsToItsComponent(t *testing.T) {
	r := read(t, "src/pages/user.home.vue", `<script lang="ts">
export const size = 1;
</script>
<template>
	<MkHelp @click="save" @close="emit('close')" />
</template>
<script setup lang="ts">
import { a, b, c } from './lib';
const props = defineProps<{ id: string }>();
const total = a(props.id);
const MkHelp = defineAsyncComponent(() => import('./MkHelp.vue'));
onMounted(b);
function save() { c(); external(); }
</script>`)
	var symbols []string
	for _, s := range r.symbols {
		symbols = append(symbols, s.Visibility+" "+s.Qualified+" < "+s.ParentQualified)
	}
	if wanted := []string{"public user_home < ", "public user_home.size < user_home", "private user_home.props < user_home", "private user_home.total < user_home", "private user_home.MkHelp < user_home", "private user_home.save < user_home"}; !slices.Equal(symbols, wanted) {
		t.Errorf("symbols = %q", symbols)
	}
	want(t, r, "user_home", "calls a:10", "references MkHelp:11", "references b:12", "calls user_home.MkHelp:5", "calls user_home.save:5", "references user_home.props:10")
	want(t, r, "user_home.save", "calls c:13")
}

func TestReadsNoTree(t *testing.T) {
	ex := Extractor{}
	if ex.Grammar() != nil || ex.Language() != "vue" || ex.Tier() != extract.TierFull || !ex.HarvestsMentions() {
		t.Errorf("unexpected extractor %+v", ex)
	}
}

// A file is read while it is being typed, so it can end anywhere.
func TestReadsAFileCutAnywhere(t *testing.T) {
	src, err := os.ReadFile("../testdata/vue/TaskList.vue")
	if err != nil {
		t.Fatal(err)
	}
	whole := string(src) + "<p v-bind"
	for end := range len(whole) + 1 {
		read(t, "Cut.vue", whole[:end])
	}
}
