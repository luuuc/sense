package mcpio

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/blast"
	"github.com/luuuc/sense/internal/model"
)

// longChains is a subject with 30 chains, each a step (id 100+i) and the end
// that calls it (id 200+i), the steps first. The first ends are tests.
func longChains(tests int) (blast.Result, FileLookup) {
	subject := model.Symbol{ID: 1, Name: "save", Qualified: "Store.save", FileID: 1}
	r := blast.Result{Symbol: subject, TotalAffected: 60}
	for i := range 30 {
		step := model.Symbol{ID: int64(100 + i), Qualified: fmt.Sprintf("Step%d.run", i), FileID: int64(100 + i), LineStart: 1}
		r.IndirectCallers = append(r.IndirectCallers, blast.CallerHop{Symbol: step, Via: subject, Hops: 2})
	}
	for i := range 30 {
		end := model.Symbol{ID: int64(200 + i), Qualified: fmt.Sprintf("End%d.open", i), FileID: int64(200 + i), LineStart: 1}
		r.IndirectCallers = append(r.IndirectCallers, blast.CallerHop{Symbol: end, Via: r.IndirectCallers[i].Symbol, Hops: 3})
	}
	return r, func(id int64) (string, bool) {
		if id >= 200 && id < int64(200+tests) {
			return fmt.Sprintf("test/f%d_test.rb", id), true
		}
		return fmt.Sprintf("app/f%d.rb", id), true
	}
}

func indirectNames(resp BlastResponse) []string {
	var names []string
	for _, c := range resp.IndirectCallers {
		names = append(names, c.Symbol)
	}
	return names
}

func TestIndirectCallersPastTheLeadAreTheEndsOfTheirChains(t *testing.T) {
	names := func(format string, from, to int) []string {
		var out []string
		for i := from; i < to; i++ {
			out = append(out, fmt.Sprintf(format, i))
		}
		return out
	}
	for tests, want := range map[int][]string{
		0:  names("End%d.open", 0, 20),
		15: slices.Concat(names("End%d.open", 15, 30), names("Step%d.run", 20, 25)), // no test
	} {
		r, files := longChains(tests)
		got := indirectNames(BuildBlastResponse(context.Background(), r, files, nil))
		if want = slices.Concat(names("Step%d.run", 0, 20), want); !slices.Equal(got, want) {
			t.Errorf("%d tests:\ngot  %q\nwant %q", tests, got, want)
		}
	}
}

// Over budget, the tests past the tenth go first, then the snippets of test
// callers, then the added rows. What production code shows stays.
func TestAddedIndirectCallersYieldToProduction(t *testing.T) {
	r, files := longChains(0)
	build := func(tests, indirect int, testSnippet bool) BlastResponse {
		resp := BuildBlastResponse(context.Background(), r, files, nil)
		resp.IndirectCallers, resp.IndirectRest = resp.IndirectCallers[:indirect], nil
		for i := range tests {
			resp.AffectedTests = append(resp.AffectedTests, fmt.Sprintf("test/a_rather_long_name_%d_test.rb", i))
		}
		site := &CallSite{Snippet: "a snippet that takes some room in the answer"}
		resp.DirectCallers = []BlastCaller{{Symbol: "Cart.close", File: "app/cart.rb", CallSite: site}, {Symbol: "CartTest.closes", File: "test/cart_test.rb"}}
		if testSnippet {
			resp.DirectCallers[1].CallSite = site
		}
		return resp
	}
	for _, want := range []struct {
		indirect    int
		testSnippet bool
	}{{40, true}, {40, false}, {20, false}} {
		fit := build(10, want.indirect, want.testSnippet)
		fit.Truncated = true
		resp := build(40, 40, true)
		ApplyBlastBudget(&resp, estimateBlastWireTokens(&fit))
		if len(resp.AffectedTests) != 10 || len(resp.IndirectCallers) != want.indirect || !resp.Truncated ||
			resp.DirectCallers[0].CallSite == nil || (resp.DirectCallers[1].CallSite != nil) != want.testSnippet {
			t.Errorf("want %+v: %d tests, %d indirect callers, direct %+v", want, len(resp.AffectedTests), len(resp.IndirectCallers), resp.DirectCallers)
		}
	}
}

// A file affected_tests names is in the answer: a method of it does not take
// one of the first rows as a file not seen yet.
func TestPairedTestTakesNoLeadingRow(t *testing.T) {
	r, files := longChains(1)
	paired := model.Symbol{ID: 300, Qualified: "End0Test", FileID: 200}
	r.IndirectCallers = append(r.IndirectCallers, blast.CallerHop{Symbol: paired, Via: r.IndirectCallers[0].Symbol, Hops: 3})
	r.SymbolTiers = map[int64]blast.Tier{300: blast.TierTests}
	for _, hop := range r.IndirectCallers[:60] {
		r.SymbolTiers[hop.Symbol.ID] = blast.TierBreaks
	}
	r.IndirectCallers[0], r.IndirectCallers[30] = r.IndirectCallers[30], r.IndirectCallers[0] // the test first
	if got := indirectNames(BuildBlastResponse(context.Background(), r, files, nil)); slices.Contains(got, "End0.open") {
		t.Errorf("a test the answer names already takes a row: %q", got)
	}
}

// A list short enough to be shown whole still loses its steps before its ends.
func TestShortListKeepsTheEndsOfItsChainsUnderPressure(t *testing.T) {
	r, files := longChains(0)
	r.IndirectCallers = append(r.IndirectCallers[:25:25], r.IndirectCallers[50:55]...)
	resp := BuildBlastResponse(context.Background(), r, files, nil)
	resp.IndirectCallers = resp.IndirectCallers[:25]
	fits := estimateBlastWireTokens(&resp) + 10

	resp = BuildBlastResponse(context.Background(), r, files, nil)
	ApplyBlastBudget(&resp, fits)
	want := []string{"End20.open", "End21.open", "End22.open", "End23.open", "End24.open"}
	if got := indirectNames(resp)[20:]; !slices.Equal(got, want) {
		t.Errorf("past the lead: %q, want %q", got, want)
	}
}

// A controller is where a chain starts whether or not a test calls it. The
// symbols Sense adds to link a message to its handler start nothing.
func TestTestsAndPlumbingDoNotChangeWhereAChainStarts(t *testing.T) {
	r, files := longChains(15)
	tested, plumbing := r.IndirectCallers[45].Symbol, &r.IndirectCallers[46].Symbol
	r.IndirectCallers[30].Via = tested // End0.open, a test
	plumbing.Qualified = "mediator:Saved"
	resp := BuildBlastResponse(context.Background(), r, files, nil)
	got := indirectNames(resp)
	if got[20] != tested.Qualified {
		t.Errorf("%s has a test and is not the first start listed: %q", tested.Qualified, got)
	}
	if slices.Contains(got, "mediator:Saved") {
		t.Errorf("plumbing listed before real callers: %q", got)
	}
}

// The indirect callers past the cap are still named, by file: an answer that
// holds every caller says so, and one over its budget drops these first.
func TestIndirectCallersPastTheCapAreListedByFile(t *testing.T) {
	r, files := longChains(0)
	resp := BuildBlastResponse(context.Background(), r, files, nil)
	rest := 0
	for _, names := range resp.IndirectRest {
		rest += len(names)
	}
	if len(resp.IndirectCallers) != indirectEnumCap || rest != 60-indirectEnumCap {
		t.Fatalf("%d indirect callers and %d more by file, want %d and %d", len(resp.IndirectCallers), rest, indirectEnumCap, 60-indirectEnumCap)
	}
	if got := resp.IndirectRest["app/f129.rb"]; !slices.Equal(got, []string{"Step29.run:1"}) {
		t.Errorf("app/f129.rb lists %q, want Step29.run:1", got)
	}
	if resp.Completeness.Verdict != "complete" || resp.Completeness.Hidden != 0 {
		t.Errorf("verdict %+v, want complete: every caller is in the answer", resp.Completeness)
	}

	fit := BuildBlastResponse(context.Background(), r, files, nil)
	fit.IndirectRest, fit.Truncated = map[string][]string{"app/f100.rb": {"x"}}, true
	ApplyBlastBudget(&resp, estimateBlastWireTokens(&fit))
	if len(resp.IndirectCallers) != indirectEnumCap || len(resp.IndirectRest) > 1 || !resp.Truncated {
		t.Errorf("over budget: %d indirect callers, %d files of more, want the rows kept and the rest dropped", len(resp.IndirectCallers), len(resp.IndirectRest))
	}
	if resp.Completeness.Verdict != "partial" || resp.Completeness.Hidden < 19 {
		t.Errorf("verdict %+v, want partial once callers were dropped", resp.Completeness)
	}
}

// A walk that the hop limit stopped says so, and how to go on.
func TestBlastSaysWhenTheHopLimitStoppedIt(t *testing.T) {
	r, files := longChains(0)
	r.BeyondMaxHops, r.MaxHops = 7, 5
	resp := BuildBlastResponse(context.Background(), r, files, nil)
	want := "Stopped at 5 hops: at least 7 more callers are one hop further, and total_affected counts neither them nor what calls them. Call again with max_hops: 50."
	if resp.BeyondMaxHops != 7 || resp.Completeness.Verdict != "partial" || !strings.HasPrefix(resp.Completeness.Advice, want) {
		t.Errorf("beyond %d, verdict %+v\nwant partial with %q", resp.BeyondMaxHops, resp.Completeness, want)
	}
	r.Capped = true
	resp = BuildBlastResponse(context.Background(), r, files, nil)
	if want := "run sense_blast on the callers listed last"; !strings.Contains(resp.Completeness.Advice, want) || strings.Contains(resp.Completeness.Advice, "max_hops:") {
		t.Errorf("more callers than one answer keeps: advice %q, want %q and no higher limit", resp.Completeness.Advice, want)
	}
}
