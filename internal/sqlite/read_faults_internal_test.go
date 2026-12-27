package sqlite

import (
	"context"
	"testing"

	"github.com/luuuc/sense/internal/index"
)

// A row that cannot be read is an error: an answer that leaves it out would
// pass for a complete one.
func TestReadsReportARowTheyCannotRead(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		query string
		mode  rowsFaultMode
		read  func(a *Adapter) error
	}{
		"types of calls": {"sense_call_types t ON", rowsFaultScan, func(a *Adapter) error {
			_, err := a.CallTypes(ctx, []int64{1})
			return err
		}},
		"inherited calls": {"WITH pair(method", rowsFaultScan, func(a *Adapter) error {
			_, err := InheritedCalls(ctx, a.db, []Override{{Method: 1, Parent: 2}})
			return err
		}},
		"files linked to a name": {"WITH named(id)", rowsFaultScan, func(a *Adapter) error {
			_, err := a.FilesLinkedTo(ctx, "save", "a.py", "b.py")
			return err
		}},
		"symbols": {"FROM sense_symbols", rowsFaultNext, func(a *Adapter) error {
			_, err := a.Query(ctx, index.Filter{FileID: 1})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			a := &Adapter{db: openFaultDB(t)}
			armRowsFault(tc.query, tc.mode)
			defer disarmRowsFault()
			if err := tc.read(a); err == nil {
				t.Error("the failure was swallowed")
			}
		})
	}
}
