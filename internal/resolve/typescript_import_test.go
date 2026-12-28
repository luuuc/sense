package resolve_test

import (
	"testing"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

// Two same-named services in two folders, the shape import paths exist to tell
// apart, plus a folder whose index.ts defines the class.
func tsImportRefs() []model.SymbolRef {
	return []model.SymbolRef{
		{ID: 1, Qualified: "PaymentsService", FileID: 10, Language: "typescript", Path: "src/a/payments.service.ts"},
		{ID: 2, Qualified: "PaymentsService.capture", FileID: 10, Language: "typescript", Path: "src/a/payments.service.ts"},
		{ID: 3, Qualified: "PaymentsService", FileID: 20, Language: "typescript", Path: "src/b/payments.service.ts"},
		{ID: 4, Qualified: "PaymentsService.capture", FileID: 20, Language: "typescript", Path: "src/b/payments.service.ts"},
		{ID: 5, Qualified: "Helper", FileID: 30, Language: "typescript", Path: "src/util/helper/index.ts"},
		{ID: 6, Qualified: "OrdersService.charge", FileID: 40, Language: "typescript", Path: "src/orders/orders.service.ts"},
	}
}

func tsImportReq(target, importPath, inPkg string) resolve.Request {
	return resolve.Request{
		Target:           target,
		TargetImportPath: importPath,
		TargetInPackage:  inPkg,
		Kind:             model.EdgeCalls,
		SourceFileID:     40,
		BaseConfidence:   1.0,
	}
}

func TestTypeScriptImportPathPicksTheImportedFile(t *testing.T) {
	ix := resolve.NewIndex(tsImportRefs())
	cases := []struct {
		name, path, inPkg string
		want              int64
	}{
		{"relative file", "./src/b/payments.service", "PaymentsService.capture", 4},
		{"other folder", "./src/a/payments.service", "PaymentsService", 1},
		{"ESM .js suffix", "./src/b/payments.service.js", "PaymentsService", 3},
		{"folder index", "./src/util/helper", "Helper", 5},
	}
	for _, c := range cases {
		r, ok := ix.Resolve(tsImportReq(c.inPkg, c.path, c.inPkg))
		if !ok || r.SymbolID != c.want || r.Confidence != 1.0 || r.Ambiguous {
			t.Errorf("%s: got %+v ok=%v, want ID %d at 1.0", c.name, r, ok, c.want)
		}
	}
}

// A miss (file not indexed, or the name not in it) takes the old lane unchanged.
func TestTypeScriptImportPathMissFallsBack(t *testing.T) {
	ix := resolve.NewIndex(tsImportRefs())
	r, ok := ix.Resolve(tsImportReq("PaymentsService", "./src/zzz/gone", "PaymentsService"))
	if !ok || !r.Ambiguous {
		t.Errorf("unindexed file: got %+v ok=%v, want the old ambiguous bind", r, ok)
	}
	r, ok = ix.Resolve(tsImportReq("PaymentsService", "./src/util/helper", "PaymentsService"))
	if !ok || !r.Ambiguous {
		t.Errorf("name not in file: got %+v ok=%v, want the old ambiguous bind", r, ok)
	}
	// The class is in the imported file but the member is not: still a miss.
	r, ok = ix.Resolve(tsImportReq("PaymentsService.refund", "./src/a/payments.service", "PaymentsService.refund"))
	if ok && r.Confidence == 1.0 {
		t.Errorf("member not in file: got %+v, want no import-path bind", r)
	}
	if !ix.IsTSJSFile(40) || ix.IsTSJSFile(99) {
		t.Error("IsTSJSFile: want true for the TS source, false for an unknown file")
	}
}

// A barrel's `export { updateField } from './fields'` leaves a constant stub in
// index.ts. The lane must not bind a call to the stub; it declines so the old
// lane decides exactly as it did before the annotation existed.
func TestTypeScriptImportPathSkipsBarrelStubs(t *testing.T) {
	refs := []model.SymbolRef{
		{ID: 1, Qualified: "updateField", FileID: 10, Language: "typescript", Path: "src/api/index.ts", Kind: model.KindConstant},
		{ID: 2, Qualified: "updateField", FileID: 11, Language: "typescript", Path: "src/api/fields.ts", Kind: model.KindFunction},
		{ID: 3, Qualified: "run", FileID: 40, Language: "typescript", Path: "src/cmd.ts", Kind: model.KindFunction},
	}
	ix := resolve.NewIndex(refs).WithTSReexports([]resolve.TSReexport{{FileID: 10, Name: "updateField", Original: "updateField", Module: "./elsewhere"}})
	got, gotOK := ix.Resolve(tsImportReq("updateField", "./src/api", "updateField"))
	want, wantOK := ix.Resolve(tsImportReq("updateField", "", ""))
	if got != want || gotOK != wantOK {
		t.Errorf("annotated = %+v (%v), want the old lane's %+v (%v)", got, gotOK, want, wantOK)
	}
}

// `import * as fmt from './fmt'; fmt.money()` has a lowercase receiver, which
// the extractor rates unresolved. The import is the witness: a bind inside the
// imported file is as certain as any other, so it carries full confidence.
func TestTypeScriptImportPathHitIsWitnessed(t *testing.T) {
	refs := append(tsImportRefs(), model.SymbolRef{ID: 7, Qualified: "money", FileID: 50, Language: "typescript", Path: "src/orders/fmt.ts", Kind: model.KindFunction})
	req := tsImportReq("fmt.money", "./src/orders/fmt", "money")
	req.BaseConfidence = 0.3
	r, ok := resolve.NewIndex(refs).Resolve(req)
	if !ok || r.SymbolID != 7 || r.Confidence != 1.0 {
		t.Errorf("namespace call = %+v ok=%v, want ID 7 at 1.0", r, ok)
	}
}

// A monorepo's module table: a tsconfig alias to a library barrel, a wildcard
// alias, a baseUrl folder, a workspace package, and declared npm dependencies
// (one of them also a workspace package, as `workspace:*` deps are).
func tsModules() resolve.TSModules {
	return resolve.TSModules{
		Aliases: []resolve.TSAlias{
			{Scope: ".", Pattern: "@app/util", Targets: []string{"libs/util/src/index.ts"}},
			{Scope: ".", Pattern: "@app/kafka/*", Targets: []string{"packages/kafka/src/*"}},
			{Scope: ".", Pattern: "*", Targets: []string{"packages/web/src/*"}},
			// Two apps map "@/*" to their own src: the importing file's app wins.
			{Scope: "apps/a", Pattern: "@/*", Targets: []string{"apps/a/src/*"}},
			{Scope: "apps/b", Pattern: "@/*", Targets: []string{"apps/b/src/*"}},
		},
		Packages:     map[string]string{"@app/ui": "libs/ui"},
		Dependencies: map[string]bool{"formik": true, "@nestjs/common": true, "@app/ui": true},
	}
}

func tsModuleRefs() []model.SymbolRef {
	return append(tsImportRefs(),
		model.SymbolRef{ID: 10, Qualified: "Helper", FileID: 60, Language: "typescript", Path: "libs/util/src/index.ts", Kind: model.KindClass},
		model.SymbolRef{ID: 11, Qualified: "Producer", FileID: 61, Language: "typescript", Path: "packages/kafka/src/producer.ts", Kind: model.KindClass},
		model.SymbolRef{ID: 12, Qualified: "Card", FileID: 62, Language: "tsx", Path: "packages/web/src/components/card.tsx", Kind: model.KindFunction},
		model.SymbolRef{ID: 13, Qualified: "Button", FileID: 63, Language: "typescript", Path: "libs/ui/src/index.ts", Kind: model.KindClass},
		model.SymbolRef{ID: 14, Qualified: "Form", FileID: 64, Language: "tsx", Path: "libs/form/Form.tsx", Kind: model.KindFunction},
		model.SymbolRef{ID: 15, Qualified: "Nav", FileID: 70, Language: "tsx", Path: "apps/a/src/nav.tsx", Kind: model.KindFunction},
		model.SymbolRef{ID: 16, Qualified: "Nav", FileID: 71, Language: "tsx", Path: "apps/b/src/nav.tsx", Kind: model.KindFunction},
		model.SymbolRef{ID: 17, Qualified: "Page", FileID: 72, Language: "tsx", Path: "apps/b/src/page.tsx", Kind: model.KindFunction},
	)
}

func TestTypeScriptBareSpecifiersMapThroughTheModuleTable(t *testing.T) {
	ix := resolve.NewIndex(tsModuleRefs()).WithTSModules(tsModules())
	cases := []struct {
		name, spec, inPkg string
		want              int64
	}{
		{"tsconfig alias", "@app/util", "Helper", 10},
		{"wildcard alias", "@app/kafka/producer", "Producer", 11},
		{"baseUrl", "components/card", "Card", 12},
		{"workspace package", "@app/ui", "Button", 13},
	}
	for _, c := range cases {
		r, ok := ix.Resolve(tsImportReq(c.inPkg, c.spec, c.inPkg))
		if !ok || r.SymbolID != c.want || r.Confidence != 1.0 {
			t.Errorf("%s: got %+v ok=%v, want ID %d at 1.0", c.name, r, ok, c.want)
		}
	}
}

// A declared npm dependency or a node builtin is proof the target is not in
// the repo: dropped, never bound to a same-named local (`Form` from formik).
// A bare specifier with no such proof falls back to the old lane.
func TestTypeScriptExternalImportsDropAndUnknownOnesFallBack(t *testing.T) {
	ix := resolve.NewIndex(tsModuleRefs()).WithTSModules(tsModules())
	for _, spec := range []string{"formik", "node:fs", "@nestjs/common/decorators"} {
		r, ok := ix.Resolve(tsImportReq("Form", spec, "Form"))
		if ok || !r.External {
			t.Errorf("%s: got %+v ok=%v, want an External drop", spec, r, ok)
		}
	}
	for _, spec := range []string{"some-webpack-alias", "@app/ui/missing"} {
		got, gotOK := ix.Resolve(tsImportReq("Form", spec, "Form"))
		want, wantOK := ix.Resolve(tsImportReq("Form", "", ""))
		if got != want || gotOK != wantOK {
			t.Errorf("%s: got %+v (%v), want the old lane's %+v (%v)", spec, got, gotOK, want, wantOK)
		}
	}
}

func TestTypeScriptAliasesAreScopedToTheirTsconfig(t *testing.T) {
	ix := resolve.NewIndex(tsModuleRefs()).WithTSModules(tsModules())
	req := tsImportReq("Nav", "@/nav", "Nav")
	req.SourceFileID = 72 // apps/b/src/page.tsx
	r, ok := ix.Resolve(req)
	if !ok || r.SymbolID != 16 || r.Confidence != 1.0 {
		t.Errorf("apps/b import of @/nav = %+v ok=%v, want ID 16 (apps/b) at 1.0", r, ok)
	}
}

// A library reached through an alias to its index.ts barrel:
//
//	libs/util/src/index.ts      export * from './lib'; export { default as Widget } from './widget'
//	libs/util/src/lib/index.ts  export { Helper } from './helper'   (leaves a Helper stub)
//	libs/util/src/lib/helper.ts class Helper { make() }
//
// plus two barrels that star-export each other (a cycle) and a same-named
// Helper elsewhere (the bait the old lane would pick).
func barrelIndex() *resolve.Index {
	refs := []model.SymbolRef{
		{ID: 1, Qualified: "Helper", FileID: 2, Language: "typescript", Path: "libs/util/src/lib/index.ts", Kind: model.KindConstant},
		{ID: 2, Qualified: "Helper", FileID: 3, Language: "typescript", Path: "libs/util/src/lib/helper.ts", Kind: model.KindClass},
		{ID: 3, Qualified: "Helper.make", FileID: 3, Language: "typescript", Path: "libs/util/src/lib/helper.ts", Kind: model.KindMethod},
		{ID: 4, Qualified: "Widget", FileID: 4, Language: "typescript", Path: "libs/util/src/widget.ts", Kind: model.KindClass},
		{ID: 5, Qualified: "Helper", FileID: 5, Language: "typescript", Path: "apps/other/helper.ts", Kind: model.KindClass},
		{ID: 6, Qualified: "run", FileID: 40, Language: "typescript", Path: "apps/api/run.ts", Kind: model.KindFunction},
		{ID: 7, Qualified: "x", FileID: 1, Language: "typescript", Path: "libs/util/src/index.ts", Kind: model.KindConstant},
		{ID: 8, Qualified: "y", FileID: 8, Language: "typescript", Path: "libs/loop/a.ts", Kind: model.KindConstant},
		{ID: 9, Qualified: "z", FileID: 9, Language: "typescript", Path: "libs/loop/b.ts", Kind: model.KindConstant},
	}
	return resolve.NewIndex(refs).
		WithTSModules(resolve.TSModules{Aliases: []resolve.TSAlias{{Scope: ".", Pattern: "@app/util", Targets: []string{"libs/util/src/index.ts"}}}}).
		WithTSReexports([]resolve.TSReexport{
			{FileID: 1, Name: "*", Module: "./libs/util/src/lib"},
			{FileID: 1, Name: "Widget", Original: "default", Module: "./libs/util/src/widget"},
			{FileID: 2, Name: "Helper", Original: "Helper", Module: "./libs/util/src/lib/helper"},
			{FileID: 8, Name: "*", Module: "./libs/loop/b"},
			{FileID: 9, Name: "*", Module: "./libs/loop/a"},
		})
}

func TestTypeScriptBarrelsAreFollowedToTheDefiningFile(t *testing.T) {
	ix := barrelIndex()
	cases := []struct {
		spec, inPkg string
		want        int64
	}{
		{"@app/util", "Helper", 2},
		{"@app/util", "Helper.make", 3},
		{"@app/util", "Widget", 4},
		{"./libs/util/src/lib", "Helper", 2},
	}
	for _, c := range cases {
		r, ok := ix.Resolve(tsImportReq(c.inPkg, c.spec, c.inPkg))
		if !ok || r.SymbolID != c.want || r.Confidence != 1.0 {
			t.Errorf("%s %s = %+v ok=%v, want ID %d at 1.0", c.spec, c.inPkg, r, ok, c.want)
		}
	}
}

func TestTypeScriptBarrelCycleFallsBack(t *testing.T) {
	ix := barrelIndex()
	got, gotOK := ix.Resolve(tsImportReq("Helper", "./libs/loop/a", "Helper"))
	want, wantOK := ix.Resolve(tsImportReq("Helper", "", ""))
	if got != want || gotOK != wantOK {
		t.Errorf("cycle = %+v (%v), want the old lane's %+v (%v)", got, gotOK, want, wantOK)
	}
}

// The re-export edges themselves are bookkeeping for the table above; the
// lane drops them so they never become stored imports rows.
func TestTypeScriptReexportEdgesAreDropped(t *testing.T) {
	req := tsImportReq("Helper", "./libs/util/src/lib/helper", "Helper")
	req.Kind = model.EdgeImports
	if r, ok := barrelIndex().Resolve(req); ok {
		t.Errorf("imports edge bound to %+v, want dropped", r)
	}
}

// An abstract I18n and the I18n that implements it have the same name. The one
// that is imported says whose parents have the method, and a loop of parents
// ends.
func TestTypeScriptInheritedMethodIsTheImportedClasss(t *testing.T) {
	ts := func(id int64, qualified string, kind model.SymbolKind, file int64, path string) model.SymbolRef {
		return model.SymbolRef{ID: id, Qualified: qualified, Kind: kind, FileID: file, Path: path, Language: "typescript"}
	}
	ix := resolve.NewIndex([]model.SymbolRef{
		ts(1, "I18n", model.KindClass, 10, "lib/i18n.ts"),
		ts(2, "Translation", model.KindClass, 20, "lib/translation.ts"),
		ts(3, "Translation.t", model.KindMethod, 20, "lib/translation.ts"),
		ts(4, "I18n", model.KindClass, 30, "app/i18n.ts"),
		ts(5, "I18n.t", model.KindMethod, 30, "app/i18n.ts"),
		ts(6, "Page.render", model.KindMethod, 40, "app/page.ts"),
	})
	ix.AddTSParent(1, 2)
	ix.AddTSParent(2, 1)
	ix.AddTSParent(1, 99) // not a TypeScript class
	r, ok := ix.Resolve(tsImportReq("I18n.t", "./lib/i18n", "I18n.t"))
	if !ok || r.SymbolID != 3 || r.Confidence != 1.0 {
		t.Errorf("I18n.t = %+v ok=%v, want Translation.t at 1.0", r, ok)
	}
	if r, ok := ix.Resolve(tsImportReq("I18n.gone", "./lib/i18n", "I18n.gone")); ok {
		t.Errorf("a method no parent has is bound to %+v", r)
	}
}
