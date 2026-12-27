package golang

import (
	"errors"
	"slices"
	"testing"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

type valueEmitter struct {
	refs   []string
	refuse string
}

func (e *valueEmitter) Symbol(extract.EmittedSymbol) error { return nil }
func (e *valueEmitter) Edge(edge extract.EmittedEdge) error {
	if edge.Kind != model.EdgeReferences || edge.TargetInPackage == "" && edge.FieldChain == "" {
		return nil
	}
	if edge.TargetQualified == e.refuse {
		return errors.New("refused")
	}
	e.refs = append(e.refs, edge.TargetQualified+" "+edge.TargetInPackage+edge.FieldChain)
	return nil
}

func valuesOf(t *testing.T, src, refuse string) ([]string, error) {
	t.Helper()
	e := &valueEmitter{refuse: refuse}
	err := extractSource(t, src, e)
	return e.refs, err
}

func extractSource(t *testing.T, src string, e extract.Emitter) error {
	t.Helper()
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(Extractor{}.Grammar()); err != nil {
		t.Fatal(err)
	}
	tree := parser.Parse([]byte(src), nil)
	defer tree.Close()
	return Extractor{}.Extract(tree, []byte(src), "p.go", e)
}

func TestWhatMayBeAFunctionValue(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		want []string
	}{
		"an argument":              {"use(run)", []string{"p.run run"}},
		"a method":                 {"use(h.Go)", []string{"h.Go H"}},
		"a method of a field":      {"use(h.svc.Go)", []string{"h.svc.Go H.svc"}},
		"another package's":        {"use(store.Open)", []string{"store.Open Open"}},
		"a method expression":      {"use(H.Go, (*H).Go)", []string{"p.H.Go H.Go", "p.H.Go H.Go"}},
		"once":                     {"use(run); use(run)", []string{"p.run run"}},
		"called too":               {"run(); use(run)", nil},
		"the value, not the key":   {"use(T{key: run})", []string{"p.run run"}},
		"an operand":               {"_ = run == nil", nil},
		"a local, a builtin":       {"x := 1; use(x, x.y, nil, true)", nil},
		"a variable of the file":   {"use(table, table.x)", nil},
		"off a call or an element": {"use(get().Go, list[0].Go, (<-list).Go)", nil},
	} {
		src := "package p\n\nimport \"example.com/store\"\n\nvar table = store.T{}\n\nfunc (h *H) f() { " + c.body + " }\n"
		if got, err := valuesOf(t, src, ""); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q %v, want %q", name, got, err, c.want)
		}
	}
}

func TestAPackageVariableHoldsItsFunctions(t *testing.T) {
	got, err := valuesOf(t, "package p\n\nvar a = Cmd{Run: run, Pre: func(h *H) { use(h.Go) }}\n\nvar b int\n", "")
	if want := []string{"p.run run", "h.Go H"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("got %q %v, want %q", got, err, want)
	}
}

func TestARefusedValueStopsTheFile(t *testing.T) {
	for _, src := range []string{"func f() { use(run, other) }", "func (h *H) f() { use(run, other) }", "var a = T{run, other}"} {
		if _, err := valuesOf(t, "package p\n\n"+src+"\n", "p.run"); err == nil {
			t.Errorf("%s: the emitter's error was swallowed", src)
		}
	}
}
