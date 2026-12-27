package scan

import (
	"cmp"
	"slices"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
	"github.com/luuuc/sense/internal/sqlite"
)

// callTypes collects the types that calls are made on. Type is 0 for a call on
// the method's own class or on a type not known.
type callTypes []sqlite.CallType

// add takes in a resolved Java reference. Other languages' calls have no types
// in the index, and are read as calls on any.
func (c *callTypes) add(ix *resolve.Index, pe *pendingEdge, r resolve.Result) {
	if pe.Kind == model.EdgeCalls && pe.SourceID != 0 && ix.IsJavaFile(pe.FileID) {
		*c = append(*c, sqlite.CallType{Source: pe.SourceID, Target: r.SymbolID, Type: r.MadeOn})
	}
}

// known returns what to store: the types of the calls from one symbol to
// another, unless one of those may be on any type.
func (c callTypes) known() []sqlite.CallType {
	slices.SortFunc(c, func(a, b sqlite.CallType) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.Target, b.Target), cmp.Compare(a.Type, b.Type))
	})
	var out []sqlite.CallType
	var untyped sqlite.CallType
	for _, t := range slices.Compact(c) {
		if t.Type == 0 {
			untyped = t
		}
		if t.Source != untyped.Source || t.Target != untyped.Target {
			out = append(out, t)
		}
	}
	return out
}
