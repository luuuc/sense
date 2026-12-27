package blast_test

import (
	"context"
	"testing"

	"github.com/luuuc/sense/internal/blast"
)

// The limit keeps Desk.begin, which two others call, over Shop.enter, the step it
// goes through. The row still names that step.
func TestIndirectCallerNamesAStepTheLimitCut(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"shop/Till.java":  "package shop;\npublic class Till { void open() { } }\n",
		"shop/Aisle.java": "package shop;\npublic class Aisle { void start(Till t) { t.open(); } }\n",
		"shop/Shop.java":  "package shop;\npublic class Shop { void enter(Aisle a) { a.start(null); } }\n",
		"shop/Desk.java":  "package shop;\npublic class Desk { void begin(Shop s) { s.enter(null); } }\n",
		"shop/Web.java":   "package shop;\npublic class Web { void get(Desk d) { d.begin(null); } void post(Desk d) { d.begin(null); } }\n",
	})
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "Till.open")}, blast.Options{MaxResults: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.IndirectCallers) != 1 || res.IndirectCallers[0].Symbol.Qualified != "Desk.begin" || res.IndirectCallers[0].Via.Qualified != "Shop.enter" {
		t.Errorf("got %+v, want Desk.begin via Shop.enter", res.IndirectCallers)
	}
}
