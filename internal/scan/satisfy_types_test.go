package scan

import (
	"testing"

	"github.com/luuuc/sense/internal/model"
)

func TestMethodTypes(t *testing.T) {
	t.Parallel()
	aliases := map[string]bool{"Options": true}
	for snippet, want := range map[string]string{
		"GetByID(ctx context.Context, tenantID uint64, id string) (*types.Model, error)":            "Context,uint64,string,->*Model,error,",
		"func (r *repo) GetByID(ctx context.Context, tenantID uint64, id string) (*Model, error) {": "Context,uint64,string,->*Model,error,",
		"func (r repo) Pair(a, b string, rest ...int) {":                                            "string,string,...int,->",
		"func (r *repo) Kind() string { return \"x\" }":                                             "->string,",
		"Kind() string // what it is":                                                               "->string,",
		"Raw(p []byte, m map[string]rune) interface{}":                                              "[]uint8,map[string]int32,->any,",
		"Raw(p []uint8, m map[string]int32) any":                                                    "[]uint8,map[string]int32,->any,",
		"Each(fn func(ctx context.Context, n int) error)":                                           "func(Context,int,->error,),->",
		"Each(func(context.Context, int) error)":                                                    "func(Context,int,->error,),->",
		"Set(o *api.Options)":                                                                       "",
		"Sum() [size]byte":                                                                          "",
		"Watch() <-chan int":                                                                        "",
		"Page() List[Item]":                                                                         "",
		"Do(x interface{ Close() error })":                                                          "",
		"func (r *Repo[T]) Get(id string) T {":                                                      "",
		"func Get(id string) string {":                                                              "",
		"func (r *repo) Cut(ctx context.Context,":                                                   "",
		"Cut(ctx context.Context,":                                                                  "",
		"io.Reader":                                                                                 "",
		"A(); B()":                                                                                  "",
		"":                                                                                          "",
		") + interface{ A()":                                                                        "",
	} {
		if got := methodTypes(snippet, aliases); got != want {
			t.Errorf("%s\n got %q\nwant %q", snippet, got, want)
		}
	}
}

// Two storage types answer GetByID with three parameters and two results each.
// Only one of them can stand behind an interface that returns a model.
func TestSatisfyComparesTypes(t *testing.T) {
	t.Parallel()
	pid := func(i int64) *int64 { return &i }
	method := func(id, parent int64, name, snippet string) model.Symbol {
		return model.Symbol{ID: id, Name: name, Kind: model.KindMethod, FileID: 1, ParentID: pid(parent), Snippet: snippet}
	}
	got := satisfyPairs(t, []model.Symbol{
		{ID: 1, Name: "Models", Kind: model.KindInterface, FileID: 1, Snippet: "type Models interface {"},
		method(11, 1, "GetByID", "GetByID(ctx context.Context, tenant uint64, id string) (*types.Model, error)"),
		{ID: 2, Name: "Skills", Kind: model.KindInterface, FileID: 1, Snippet: "type Skills interface {"},
		method(12, 2, "GetByID", "GetByID(ctx context.Context, tenant uint64, id string) (*types.Skill, error)"),
		{ID: 3, Name: "Store", Kind: model.KindInterface, FileID: 1, Snippet: "type Store[T any] interface {"},
		method(13, 3, "GetByID", "GetByID(ctx context.Context, tenant uint64, id string) (T, error)"),
		{ID: 4, Name: "Aliased", Kind: model.KindInterface, FileID: 1, Snippet: "type Aliased interface {"},
		method(14, 4, "GetByID", "GetByID(ctx context.Context, tenant uint64, id string) (*Old, error)"),
		{ID: 5, Name: "Old", Kind: model.KindType, FileID: 1, Snippet: "Old = types.Model"},
		{ID: 9, Name: "modelRepo", Kind: model.KindClass, FileID: 1, Snippet: "type modelRepo struct {"},
		method(19, 9, "GetByID", "func (r *modelRepo) GetByID(ctx context.Context, tenant uint64, id string) (*Model, error) {"),
	}, nil)
	want := map[[2]int64]bool{{9, 1}: true, {9, 3}: true, {9, 4}: true}
	if len(got) != len(want) {
		t.Errorf("got %v, want %v", got, want)
	}
	for p := range want {
		if !got[p] {
			t.Errorf("missing %v", p)
		}
	}
}

func TestWhatIsCertainOfTwoMethods(t *testing.T) {
	t.Parallel()
	a := arity{params: 1, results: 1, known: true, types: "int,->error,"}
	other := a
	other.types = "string,->error,"
	if got := a.either(a); got != a {
		t.Errorf("the same twice: %+v", got)
	}
	if got := a.either(other); got != (arity{params: 1, results: 1, known: true}) {
		t.Errorf("types that differ leave the counts: %+v", got)
	}
	if got := a.either(arity{known: true}); got.known {
		t.Errorf("counts that differ leave nothing: %+v", got)
	}
	if a.compatible(other) || !a.compatible(arity{params: 1, results: 1, known: true}) {
		t.Error("types are compared when both are told, and only then")
	}
}
