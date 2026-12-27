package resolve_test

import (
	"testing"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

func TestDispatchTargets(t *testing.T) {
	ix := resolve.NewIndex([]model.SymbolRef{
		{ID: 1, Qualified: `symfony-dispatch:App\Placed`, FileID: 10},
		{ID: 2, Qualified: `symfony-dispatch:App\Placed`, FileID: 11},
		{ID: 3, Qualified: `App\Placed`, FileID: 12},
	})
	for target, want := range map[string]struct {
		n  int
		ok bool
	}{
		`symfony-dispatch:App\Placed`: {2, true},
		`symfony-dispatch:App\Closed`: {0, true},
		`App\Placed`:                  {0, false},
	} {
		refs, ok := ix.DispatchTargets(resolve.Request{Target: target, Kind: model.EdgeCalls, SourceFileID: 13})
		if len(refs) != want.n || ok != want.ok {
			t.Errorf("%s: %d targets, %v; want %d, %v", target, len(refs), ok, want.n, want.ok)
		}
	}
}
