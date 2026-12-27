package sqlite_test

import (
	"context"
	"maps"
	"testing"

	"github.com/luuuc/sense/internal/sqlite"
)

// Middle and Other extend Base, and Child extends Middle. The caller 50 calls
// Base.save on a type.
func openCallOn(t *testing.T, types ...int64) *sqlite.Adapter {
	a := openOverrides(t, overrideTree, `INSERT INTO sense_symbols (id, file_id, name, qualified, kind, line_start, line_end) VALUES (50, 1, 'run', 'run', 'function', 50, 51)`,
		`INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence) VALUES
		(30, 20, 'inherits', 1, 1.0), (20, 10, 'inherits', 1, 1.0), (40, 10, 'inherits', 1, 1.0), (50, 11, 'calls', 1, 1.0)`)
	var calls []sqlite.CallType
	for _, id := range types {
		calls = append(calls, sqlite.CallType{Source: 50, Target: 11, Type: id})
	}
	if err := a.WriteCallTypes(context.Background(), calls); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestInheritedCallsTellsByTheTypeOfTheCall(t *testing.T) {
	for name, tc := range map[string]struct {
		types []int64
		drop  bool
	}{
		"not known":               {nil, false},
		"the class itself":        {[]int64{20}, false},
		"a class below":           {[]int64{30}, false},
		"the parent":              {[]int64{10}, false},
		"a sibling":               {[]int64{40}, true},
		"a sibling and the class": {[]int64{40, 20}, false},
	} {
		got, err := sqlite.InheritedCalls(context.Background(), openCallOn(t, tc.types...).DB(), []sqlite.Override{{Method: 21, Parent: 11}})
		if _, dropped := got[sqlite.InheritedCall{Caller: 50, Parent: 11}]; err != nil || dropped != tc.drop {
			t.Errorf("called on %s: dropped = %v (%v), want %v", name, dropped, err, tc.drop)
		}
	}
}

func TestCallTypesGoWithTheirCall(t *testing.T) {
	ctx := context.Background()
	a := openCallOn(t, 40)
	got, err := a.CallTypes(ctx, []int64{1})
	if want := map[sqlite.CallType]bool{{Source: 50, Target: 11, Type: 40}: true}; err != nil || !maps.Equal(got[1], want) {
		t.Fatalf("got %v (%v), want %v", got, err, want)
	}
	if err := a.DeleteParsedEdges(ctx, []int64{1}); err != nil {
		t.Fatal(err)
	}
	if got, err := a.CallTypes(ctx, []int64{1}); err != nil || len(got) != 0 {
		t.Errorf("got %v (%v) after the call went", got, err)
	}
}

func TestWriteCallTypesReportsAFailedWrite(t *testing.T) {
	a := openCallOn(t)
	if err := a.WriteCallTypes(context.Background(), []sqlite.CallType{{Source: 50, Target: 11, Type: 999}}); err == nil {
		t.Error("a type that is no symbol was taken")
	}
}

func TestInheritedCallsReportsFailureOfTheTypes(t *testing.T) {
	a := openCallOn(t)
	if _, err := a.DB().Exec(`DROP TABLE sense_call_types`); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlite.InheritedCalls(context.Background(), a.DB(), []sqlite.Override{{Method: 21, Parent: 11}}); err == nil {
		t.Error("a failed lookup was swallowed")
	}
}
