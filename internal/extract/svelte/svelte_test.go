package svelte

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

const imports = `<script lang="ts">
import { a, b, c, d } from './lib';
import Card from './Card.svelte';
`

func TestMarkupReachesWhatTheScriptImports(t *testing.T) {
	for markup, targets := range map[string][]string{
		`<Card />`:                              {"calls Card:5"},
		`<button on:click={a}>`:                 {"calls a:5"},
		`<button onclick={a}>`:                  {"calls a:5"},
		`<Card onSave={a} />`:                   {"calls Card:5", "references a:5"},
		`<button on:click={() => a(b)}>`:        {"calls a:5", "references b:5"},
		`<p title="{a(1)} and {b}">`:            {"calls a:5", "references b:5"},
		`{a(1)}{@html b(2)}`:                    {"calls a:5", "calls b:5"},
		`{#each a(1) as a, i (b(i))}{c}{/each}`: {"calls a:5", "calls b:5", "references c:5"},
		`{#await a() then b}{/await}`:           {"calls a:5"},
		`{#await a()}{:then b}{/await}`:         {"calls a:5"},
		`{#if x}{:else if a()}{:else}{/if}`:     {"calls a:5"},
		`<div use:a transition:b|local={{x}}>`:  {"calls a:5", "calls b:5"},
		`<Card bind:a class:b={c} let:d />`:     {"calls Card:5", "references a:5", "references c:5"},
		`<svelte:component this={Card} />`:      {"references Card:5"},
		`{$a}`:                                  {"references a:5"},
		`<Card {...a} {b} />`:                   {"calls Card:5", "references a:5", "references b:5"},
		`{unknown()}<!-- {a} --><style>{a}`:     nil,
		`{#snippet a(b)}{/snippet}`:             nil,
		`<button on:click>`:                     nil,
	} {
		t.Run(markup, func(t *testing.T) {
			want(t, read(t, "src/Page.svelte", imports+"</script>\n"+markup), "Page", targets...)
		})
	}
}

func TestScriptBelongsToItsComponent(t *testing.T) {
	r := read(t, "src/routes/+page.svelte", imports+`export let onSave = () => a();
let held = b;
const row = (a) => a.id + c(1);
function save() { row(1); external(); }
class Store { put() { d(); } }
$: total = row(held);
const help = () => import('./Help.svelte');
import('./data.json');
import(name);
</script>
<p on:click={save}>`)
	var symbols []string
	for _, s := range r.symbols {
		symbols = append(symbols, s.Visibility+" "+s.Qualified+" < "+s.ParentQualified)
	}
	if wanted := []string{"public +page < ", "private +page.row < +page", "private +page.save < +page", "private +page.Store < +page", "private +page.Store.put < +page.Store", "private +page.help < +page"}; !slices.Equal(symbols, wanted) {
		t.Errorf("symbols = %q", symbols)
	}
	want(t, r, "+page", "calls a:4", "references b:5", "calls +page.row:9", "calls +page.save:14")
	want(t, r, "+page.row", "calls c:6")
	want(t, r, "+page.save", "calls +page.row:7")
	want(t, r, "+page.Store.put", "calls d:8")
	want(t, r, "+page.help", "references Help:10")
}

func TestReadsNoTree(t *testing.T) {
	ex := Extractor{}
	if ex.Grammar() != nil || ex.Language() != "svelte" || ex.Tier() != extract.TierFull || !ex.HarvestsMentions() {
		t.Errorf("unexpected extractor %+v", ex)
	}
}

// A failing emitter stops the read, wherever it fails.
func TestEmitErrorsStop(t *testing.T) {
	src := imports + "const x = a;\nfunction f() { b() }\nimport('./Help.svelte')\n</script>\n<Card on:x={c} y={d()} />"
	for left := 0; ; left++ {
		r := &recorder{left: left}
		err := Extractor{}.ExtractRaw([]byte(src), "Page.svelte", r)
		if r.left > 0 || err == nil {
			if left < 10 {
				t.Fatalf("only %d emits", left)
			}
			return
		}
		if !errors.Is(err, errFull) {
			t.Fatalf("after %d emits: %v", left, err)
		}
	}
}

// A file is read while it is being typed, so it can end anywhere.
func TestReadsAFileCutAnywhere(t *testing.T) {
	src, err := os.ReadFile("../testdata/svelte/TaskList.svelte")
	if err != nil {
		t.Fatal(err)
	}
	whole := string(src) + "<p bind"
	for end := range len(whole) + 1 {
		read(t, "Cut.svelte", whole[:end])
	}
}
