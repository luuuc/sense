package angular

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/extract"
)

func uses(template string) []string {
	var out []string
	for _, u := range ReadTemplate([]byte(template)) {
		kind := "reads"
		switch {
		case u.Selector:
			kind = "shows"
		case u.Called:
			kind = "calls"
		}
		out = append(out, fmt.Sprintf("%s %s:%d", kind, u.Name, u.Line))
	}
	slices.Sort(out)
	return out
}

func TestTemplateNamesWhatItUses(t *testing.T) {
	for template, want := range map[string][]string{
		`<app-row></app-row><p></p>`:                                    {"shows app-row:1"},
		"<app-row />\n<app-row/>\n<other-row/>":                         {"shows app-row:1", "shows other-row:3"},
		`<ng-container><ng-content select="a"/>`:                        nil,
		`<b [title]="name" title="other">`:                              {"reads name:1"},
		"<b\n (click)=\"save($event, item)\">":                          {"calls save:2", "reads item:2"},
		`<b [(ngModel)]="name">`:                                        {"reads name:1"},
		`<b (click)="this.save()">`:                                     {"calls save:1"},
		`<b [a]="cart.total()">`:                                        {"reads cart:1"},
		`<b [a]="x" (b)="x()">`:                                         {"calls x:1"},
		`<b [a]="{ on: a, off: b }" [c]="d ? e : f">`:                   {"reads a:1", "reads b:1", "reads d:1", "reads e:1", "reads f:1"},
		`<b [a]="[...list, 'text']">`:                                   {"reads list:1"},
		`{{ price | currency: code }} {{ a || b }} {c}`:                 {"reads a:1", "reads b:1", "reads code:1", "reads price:1"},
		`<b title="for {{ name }}">`:                                    {"reads name:1"},
		`<li *ngFor="let row of rows; trackBy: byId">{{ row.id }}</li>`: {"reads byId:1", "reads rows:1"},
		`<b *ngIf="user$ | async as user; else none">{{ user.name }}</b><ng-template #none>`: {"reads user$:1"},
		`<ng-template let-item let-i="index">{{ item }}{{ i }}`:                              nil,
		`<form #f="ngForm" (ngSubmit)="send(f.value)">`:                                      {"calls send:1"},
		"@if (open(a)) {\n x } @else if (b) { }":                                             {"calls open:1", "reads a:1", "reads b:2"},
		`@for (row of rows(); track row.id) { {{ row.name }} }`:                              {"calls rows:1"},
		`@switch (mode) { @case (kind) { } }`:                                                {"reads kind:1", "reads mode:1"},
		`@let sum = a + b; {{ sum }}`:                                                        {"reads a:1", "reads b:1"},
		`@if (open(`:                                                                         {"calls open:1"},
		`<!-- <app-row [a]="b"> -->`:                                                         nil,
	} {
		slices.Sort(want)
		if got := uses(template); !slices.Equal(got, want) {
			t.Errorf("%s\nuses %q\nwant %q", template, got, want)
		}
	}
}

type recorder struct {
	edges []string
	names []string
	left  int // emits to accept before failing, or -1
}

func (r *recorder) take() error {
	if r.left == 0 {
		return errors.New("full")
	}
	r.left--
	return nil
}

func (r *recorder) Symbol(extract.EmittedSymbol) error { return r.take() }

func (r *recorder) Edge(e extract.EmittedEdge) error {
	r.edges = append(r.edges, fmt.Sprintf("%s %s %s:%d", e.SourceQualified, e.Kind, e.TargetQualified, *e.Line))
	return r.take()
}

func (r *recorder) MentionName(name string) error {
	r.names = append(r.names, name)
	return r.take()
}

const cart = "<app-row [row]=\"row\"\n (picked)=\"pick()\">{{ a.total }}</app-row>"

func TestTemplateFileIsASymbolWithTheUses(t *testing.T) {
	r := &recorder{left: -1}
	if err := (Extractor{}).Extract(nil, []byte(cart), "src/cart.component.html", r); err != nil {
		t.Fatal(err)
	}
	from := "ng-template:src/cart.component.html"
	want := []string{from + " calls ng-selector:app-row:1", from + " references row:1", from + " calls pick:2", from + " references a:2"}
	if !slices.Equal(r.edges, want) {
		t.Errorf("edges = %q, want %q", r.edges, want)
	}
	if !slices.Contains(r.names, "total") {
		t.Errorf("names = %q, want total among them", r.names)
	}
	for left := range len(r.edges) + len(r.names) + 1 {
		if err := (Extractor{}).ExtractRaw([]byte(cart), "src/cart.component.html", &recorder{left: left}); err == nil {
			t.Errorf("a failure after %d emits is lost", left)
		}
	}
}

func TestReadsNoTree(t *testing.T) {
	ex := Extractor{}
	if ex.Grammar() != nil || ex.Language() != "angular" || ex.Tier() != extract.TierFull || !ex.HarvestsMentions() {
		t.Errorf("unexpected extractor %+v", ex)
	}
}

// The other HTML of a repo is not Angular's.
func TestOnlyComponentTemplatesAreRead(t *testing.T) {
	for name, want := range map[string]bool{
		"src/cart.component.html": true, "Cart.Component.HTML": true,
		"index.html": false, "component.html": false, "cart.html": false, "html": false,
	} {
		if got := extract.ForFile(name) != nil; got != want {
			t.Errorf("%s is read: %v, want %v", name, got, want)
		}
	}
}
