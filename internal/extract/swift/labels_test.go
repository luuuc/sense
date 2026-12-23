package swift

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

func TestAcceptsFollowsSwiftArgumentRules(t *testing.T) {
	for _, tc := range []struct {
		declared, call string
		want           bool
	}{
		{"(for:)", "(for:)", true},
		{"(for:)", "(nanoseconds:)", false},
		{"(for:)", "()", false},
		{"()", "()", true},
		{"()", "(_:)", false},
		{"(_:)", "(_:)", true},
		{"(_:)", "(_:animated:)", false},
		{"(for:tolerance:=)", "(for:)", true},
		{"(until:=for:)", "(for:)", true},
		{"(until:for:)", "(for:)", false},
		{"(for:until:)", "(until:for:)", false},
		{"(_:*separator:=)", "(_:_:_:separator:)", true},
		{"(_:*)", "()", true},
		{"(with:completion:)", "(with:)&", true},
		{"(with:completion:)", "(with:)", false},
		{"(completion:)", "()&", true},
		{"(for:completion:)", "(every:)&", false},
	} {
		if got := Accepts(tc.declared, tc.call); got != tc.want {
			t.Errorf("Accepts(%q, %q) = %v, want %v", tc.declared, tc.call, got, tc.want)
		}
	}
}

// labelRec records the labels each call goes out with.
type labelRec struct {
	recorder
	calls map[string]string
}

func (r *labelRec) Edge(e extract.EmittedEdge) error {
	if e.Kind == model.EdgeCalls {
		r.calls[e.TargetQualified] = e.Labels
	}
	return r.recorder.Edge(e)
}

func TestCallsCarryTheirLabels(t *testing.T) {
	r := &labelRec{calls: map[string]string{}}
	err := run(t, `struct S {
    func go() async throws {
        plain(); positional(1, 2); labelled(for: 1, 2, by: { 3 })
        trailing(on: 1) { 2 }
        closureOnly { 2 }
        let r = try await awaited(on: queue) {
            try work()
        }
        xs.map(Icon.png(for:scale:))
    }
}
`, r)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"plain": "()", "positional": "(_:_:)", "labelled": "(for:_:by:)", "trailing": "(on:)&",
		"closureOnly": "()&", "awaited": "(on:)&", "Icon.png": "(for:scale:)",
	} {
		if got := r.calls[name]; got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}
