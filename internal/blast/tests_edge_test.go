package blast_test

import (
	"context"
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/blast"
	"github.com/luuuc/sense/internal/model"
)

// The test of a controller goes through HTTP: only its name says what it tests.
// It is in the answer, but what extends it is no part of the controller's.
func TestBlastStopsAtATestPairedByName(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"src/main/java/shop/Carts.java":        "package shop;\npublic class Carts { public void add() { } }\n",
		"src/test/java/shop/CartsTest.java":    "package shop;\npublic class CartsTest { void adds() { post(\"/carts\"); } }\n",
		"src/test/java/shop/SqlCartsTest.java": "package shop;\npublic class SqlCartsTest extends CartsTest { }\n",
		"src/main/java/shop/Till.java":         "package shop;\npublic class Till { public void open() { } }\n",
		"src/test/java/shop/TillTest.java":     "package shop;\npublic class TillTest { TillTest() { new Till().open(); } }\n",
		"src/test/java/shop/TillSuite.java":    "package shop;\npublic class TillSuite { void run() { new TillTest(); } }\n",
	})
	for subject, want := range map[string]struct {
		direct, tests []string
		indirect      int
		reason        string
	}{
		"Carts": {[]string{"CartsTest"}, []string{"src/test/java/shop/CartsTest.java"}, 0, "0 direct callers"},
		// A test that also calls the subject is one of its callers, walked on from.
		"Till.open": {[]string{"TillTest", "TillTest.TillTest"}, []string{"src/test/java/shop/TillTest.java"}, 1, "1 direct caller"},
	} {
		res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, subject)}, blast.Options{IncludeTests: true, MinConfidence: 0.3})
		if err != nil {
			t.Fatal(err)
		}
		direct := names(res.DirectCallers)
		if !slices.Equal(direct, want.direct) || !slices.Equal(res.AffectedTests, want.tests) ||
			len(res.IndirectCallers) != want.indirect || len(res.AffectedSubclasses) != 0 || res.RiskReasons[0] != want.reason {
			t.Errorf("%s: direct %q, tests %q, indirect %v, subclasses %v, %v; want %+v",
				subject, direct, res.AffectedTests, res.IndirectCallers, res.AffectedSubclasses, res.RiskReasons, want)
		}
	}
}

// When the results are cut among equals, the caller that has callers of its own
// stays. Having a test is not having a caller.
func TestBlastCutsAmongEqualsByCallersNotTests(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"src/main/java/shop/Till.java":       "package shop;\npublic class Till { public void open() { } }\n",
		"src/main/java/shop/Aisle.java":      "package shop;\npublic class Aisle { void go(Till t) { t.open(); } }\n",
		"src/main/java/shop/Booth.java":      "package shop;\npublic class Booth { void go(Till t) { t.open(); } }\n",
		"src/test/java/shop/BoothTest.java":  "package shop;\npublic class BoothTest { }\n",
		"src/test/java/shop/BoothTests.java": "package shop;\npublic class BoothTests { }\n",
	})
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "Till.open")}, blast.Options{MaxResults: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(res.DirectCallers); !slices.Equal(got, []string{"Aisle.go"}) {
		t.Errorf("kept %q, want Aisle.go, the first of two equals", got)
	}
}

func names(symbols []model.Symbol) []string {
	var out []string
	for _, s := range symbols {
		out = append(out, s.Qualified)
	}
	slices.Sort(out)
	return out
}
