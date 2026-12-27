package resolve_test

import (
	"testing"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

// goFieldIndex has two Service types, and a handler that holds one of them.
func goFieldIndex(mods ...resolve.GoModule) *resolve.Index {
	refs := []model.SymbolRef{
		{ID: 1, Qualified: "handler.Handler", FileID: 1, Language: "go", Path: "handler/h.go"},
		{ID: 2, Qualified: "orders.Service.Save", FileID: 2, Language: "go", Path: "orders/s.go"},
		{ID: 3, Qualified: "other.Service.Save", FileID: 3, Language: "go", Path: "other/s.go"},
		{ID: 4, Qualified: "orders.Left.Close", FileID: 2, Language: "go", Path: "orders/s.go"},
		{ID: 5, Qualified: "orders.Right.Close", FileID: 2, Language: "go", Path: "orders/s.go"},
	}
	const orders = "example.com/m/orders"
	return resolve.NewIndex(refs).WithGoModules(mods).WithGoFields(map[resolve.GoType]map[string]resolve.GoFieldType{
		{Dir: "handler", Name: "Handler"}: {
			"s":       {Name: "Service", ImportPath: orders},
			"db":      {Name: "DB", ImportPath: "database/sql"},
			"both":    {Name: "Both", ImportPath: orders},
			"unknown": {},
		},
		// Two embedded types with the same method, and a loop back to the first.
		{Dir: "orders", Name: "Both"}: {
			"Left":  {Name: "Left", Embedded: true},
			"Right": {Name: "Right", Embedded: true},
		},
		{Dir: "orders", Name: "Left"}: {"Both": {Name: "Both", Embedded: true}},
	})
}

func fieldCall(chain, method string) resolve.Request {
	return resolve.Request{
		Target: "h.x." + method, FieldChain: chain, Kind: model.EdgeCalls,
		SourceFileID: 1, SourceQualified: "handler.Handler.Create", BaseConfidence: 1,
	}
}

func TestGoFieldChainEndsOnTheDeclaredType(t *testing.T) {
	module := resolve.GoModule{Path: "example.com/m", Dir: "."}
	for _, c := range []struct {
		name, chain, method string
		id                  int64
		external            bool
	}{
		{"its type's method", "Handler.s", "Save", 2, false},
		{"a method the type does not have", "Handler.s", "Load", 0, false},
		{"a library's type", "Handler.db", "Save", 0, true},
		{"a field of a library's type", "Handler.db.conn", "Save", 0, true},
		{"no such method anywhere up a loop", "Handler.both", "Save", 0, false},
	} {
		r, ok := goFieldIndex(module).Resolve(fieldCall(c.chain, c.method))
		if ok != (c.id != 0) || r.SymbolID != c.id || r.External != c.external {
			t.Errorf("%s: got %+v %v", c.name, r, ok)
		}
		if ok && r.Confidence != 1 {
			t.Errorf("%s: confidence %v", c.name, r.Confidence)
		}
	}
	if r, ok := goFieldIndex(module).Resolve(fieldCall("Handler.both", "Close")); !ok || !r.Ambiguous || r.Confidence > 0.8 {
		t.Errorf("two embedded types with the method: got %+v %v", r, ok)
	}
}

// Without the type of a step the call is what it was: a guess by name.
func TestGoFieldChainWithAnUnknownStepIsAGuess(t *testing.T) {
	module := resolve.GoModule{Path: "example.com/m", Dir: "."}
	twice := []resolve.GoModule{module, {Path: "example.com/m", Dir: "copy"}}
	for name, c := range map[string]struct {
		mods  []resolve.GoModule
		chain string
	}{
		"no go.mod":             {nil, "Handler.s"},
		"two modules one path":  {twice, "Handler.s"},
		"two types":             {[]resolve.GoModule{module}, "Handler.unknown"},
		"no such field":         {[]resolve.GoModule{module}, "Handler.gone"},
		"beyond an unknown one": {[]resolve.GoModule{module}, "Handler.unknown.s"},
	} {
		if r, ok := goFieldIndex(c.mods...).Resolve(fieldCall(c.chain, "Save")); !ok || r.Confidence > 0.3 {
			t.Errorf("%s: got %+v %v, want a guess", name, r, ok)
		}
	}
}

// A chain may start on a type of another package.
func TestGoFieldChainStartsInTheImportedPackage(t *testing.T) {
	req := fieldCall("Both", "Close")
	req.TargetImportPath = "example.com/m/orders"
	r, ok := goFieldIndex(resolve.GoModule{Path: "example.com/m", Dir: "."}).Resolve(req)
	if !ok || r.SymbolID != 4 && r.SymbolID != 5 {
		t.Errorf("got %+v %v", r, ok)
	}
}

// A name used as a value is only looked for where Go would, and only if it is a
// function: `h.name` is a field far more often.
func TestGoFunctionValueIsNeverAGuess(t *testing.T) {
	refs := []model.SymbolRef{
		{ID: 1, Qualified: "web.Routes", FileID: 1, Language: "go", Path: "web/r.go", Kind: model.KindFunction},
		{ID: 2, Qualified: "web.create", FileID: 2, Language: "go", Path: "web/h.go", Kind: model.KindFunction},
		{ID: 3, Qualified: "web.limit", FileID: 2, Language: "go", Path: "web/h.go", Kind: model.KindConstant},
		{ID: 4, Qualified: "auth.Check", FileID: 3, Language: "go", Path: "auth/a.go", Kind: model.KindFunction},
		{ID: 5, Qualified: "web.H.Go", FileID: 2, Language: "go", Path: "web/h.go", Kind: model.KindMethod},
	}
	mods := []resolve.GoModule{{Path: "example.com/m", Dir: "."}}
	for _, c := range []struct {
		name, inPackage, path, chain string
		mods                         []resolve.GoModule
		id                           int64
	}{
		{"in the package", "create", "", "", mods, 2},
		{"a constant", "limit", "", "", mods, 0},
		{"another package's", "Check", "example.com/m/auth", "", mods, 4},
		{"only elsewhere", "Check", "", "", mods, 0},
		{"a library's", "Check", "net/http", "", mods, 0},
		{"no go.mod", "Check", "example.com/m/auth", "", nil, 0},
		{"a method", "", "", "H", mods, 5},
		{"a method of an unknown field", "", "", "H.svc", mods, 0},
	} {
		target := "h.Go"
		if c.inPackage != "" {
			target = "web." + c.inPackage
		}
		r, ok := resolve.NewIndex(refs).WithGoModules(c.mods).Resolve(resolve.Request{
			Target: target, TargetInPackage: c.inPackage, TargetImportPath: c.path, FieldChain: c.chain,
			Kind: model.EdgeReferences, SourceFileID: 1, SourceQualified: "web.Routes", BaseConfidence: 1,
		})
		if ok != (c.id != 0) || r.SymbolID != c.id {
			t.Errorf("%s: got %+v %v, want %d", c.name, r, ok, c.id)
		}
	}
}
