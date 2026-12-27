package sqlite

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/index"
)

// A scan asks for the symbols of one file, once per file. Reading them all each
// time took 20 seconds on a repo of 6,000 files.
func TestSymbolQueryUsesTheIndexOfItsFilter(t *testing.T) {
	a, err := Open(context.Background(), filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	for want, f := range map[string]index.Filter{
		"idx_sense_symbols_file_id": {FileID: 1},
		"idx_sense_symbols_name":    {Name: "charge", Limit: 5},
		"idx_sense_symbols_kind":    {Kind: "class"},
	} {
		q, args := symbolQuery(f)
		var id, parent, notused int
		var plan string
		if err := a.db.QueryRow("EXPLAIN QUERY PLAN "+q, args...).Scan(&id, &parent, &notused, &plan); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(plan, want) {
			t.Errorf("%+v: plan %q, want %s", f, plan, want)
		}
	}
}
