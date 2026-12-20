package resolve_test

import (
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

// Two `Validator` types in two namespaces, each with a `Validate`, plus the
// controllers that call them. File 9 is a test file.
func csharpRefs() []model.SymbolRef {
	return []model.SymbolRef{
		{ID: 1, Qualified: "Shop.Orders.Validator", Kind: model.KindClass, FileID: 1, Path: "src/Orders/Validator.cs", Language: "csharp"},
		{ID: 2, Qualified: "Shop.Orders.Validator.Validate", Kind: model.KindMethod, FileID: 1, Path: "src/Orders/Validator.cs", Language: "csharp"},
		{ID: 3, Qualified: "Shop.Users.Validator", Kind: model.KindClass, FileID: 2, Path: "src/Users/Validator.cs", Language: "csharp"},
		{ID: 4, Qualified: "Shop.Users.Validator.Validate", Kind: model.KindMethod, FileID: 2, Path: "src/Users/Validator.cs", Language: "csharp"},
		{ID: 5, Qualified: "Shop.Api.OrdersController.Post", Kind: model.KindMethod, FileID: 3, Path: "src/Api/OrdersController.cs", Language: "csharp"},
		{ID: 6, Qualified: "Shop.Users.Handler.Run", Kind: model.KindMethod, FileID: 4, Path: "src/Users/Handler.cs", Language: "csharp"},
		{ID: 7, Qualified: "Shop.Orders.Export.Csv.Writer.Run", Kind: model.KindMethod, FileID: 5, Path: "src/Orders/Export/Writer.cs", Language: "csharp"},
		{ID: 8, Qualified: "Shop.Fakes.FakeClock", Kind: model.KindClass, FileID: 9, Path: "tests/FakeClock.cs", Language: "csharp"},
		{ID: 10, Qualified: "Shop.Api.Run", Kind: model.KindMethod, FileID: 3, Path: "src/Api/OrdersController.cs", Language: "csharp"},
	}
}

func csharpCall(target, source string, file int64, usings ...string) resolve.Request {
	return resolve.Request{
		Target: target, Kind: model.EdgeCalls, SourceFileID: file,
		SourceQualified: source, BaseConfidence: 1.0, Usings: csharpUsings(usings...),
	}
}

// csharpUsings reads using directives written the short way: "Shop.Orders",
// "Alias=Some.Target" or "static Some.Type".
func csharpUsings(written ...string) []extract.Using {
	var out []extract.Using
	for _, w := range written {
		u := extract.Using{Target: w}
		if alias, target, ok := strings.Cut(w, "="); ok {
			u = extract.Using{Alias: alias, Target: target}
		} else if target, ok := strings.CutPrefix(w, "static "); ok {
			u = extract.Using{Target: target, Static: true}
		}
		out = append(out, u)
	}
	return out
}

func mustBind(t *testing.T, ix *resolve.Index, req resolve.Request, want int64) {
	t.Helper()
	r, ok := ix.Resolve(req)
	if !ok || r.SymbolID != want || r.Confidence != 1.0 {
		t.Fatalf("%s from %s (usings %v): got id=%d conf=%v ok=%v, want id=%d at 1.0",
			req.Target, req.SourceQualified, req.Usings, r.SymbolID, r.Confidence, ok, want)
	}
}

// The `using` picks which of two same-named types a written name means.
func TestCSharpUsingPicksTheImportedNamespace(t *testing.T) {
	ix := resolve.NewIndex(csharpRefs())
	mustBind(t, ix, csharpCall("Validator.Validate", "Shop.Api.OrdersController.Post", 3, "Shop.Orders"), 2)
	mustBind(t, ix, csharpCall("Validator.Validate", "Shop.Api.OrdersController.Post", 3, "System", "Shop.Users"), 4)
	mustBind(t, ix, csharpCall("Validator", "Shop.Api.OrdersController.Post", 3, "Shop.Users"), 3) // new Validator()
}

// C# looks in the enclosing namespaces, innermost outward, before any using.
func TestCSharpEnclosingNamespaceBeatsAUsing(t *testing.T) {
	ix := resolve.NewIndex(csharpRefs())
	mustBind(t, ix, csharpCall("Validator.Validate", "Shop.Users.Handler.Run", 4, "Shop.Orders"), 4)
	mustBind(t, ix, csharpCall("Validator.Validate", "Shop.Orders.Export.Csv.Writer.Run", 5, "Shop.Users"), 2)
}

// Two imported namespaces that both declare the name: the compiler would reject
// the file, so the lane does not pick, and nothing binds at full confidence.
func TestCSharpTwoImportsDeclaringTheNameIsNotAPick(t *testing.T) {
	ix := resolve.NewIndex(csharpRefs())
	r, ok := ix.Resolve(csharpCall("Validator.Validate", "Shop.Api.OrdersController.Post", 3, "Shop.Orders", "Shop.Users"))
	if ok && r.Confidence == 1.0 && !r.Ambiguous {
		t.Fatalf("an ambiguous import bound id=%d at full confidence", r.SymbolID)
	}
}

// What the lane leaves alone: a name no scope declares as a type, a method of
// the same name in an enclosing scope, `this.`/`base.`, a production source
// reaching into a test file, and any other language.
func TestCSharpLaneLeavesOtherNamesAlone(t *testing.T) {
	ix := resolve.NewIndex(csharpRefs())
	for _, req := range []resolve.Request{
		csharpCall("Unknown.Run", "Shop.Api.OrdersController.Post", 3, "Shop.Orders"),
		csharpCall("FakeClock", "Shop.Api.OrdersController.Post", 3, "Shop.Fakes"),
	} {
		if r, ok := ix.Resolve(req); ok && r.Confidence == 1.0 {
			t.Errorf("%s bound id=%d at full confidence", req.Target, r.SymbolID)
		}
	}
	// `Run` is a method in the enclosing namespace's scope, not a type: the
	// lane does not rewrite it, so the written name binds as before.
	for _, base := range []string{"Run", "this.Validate", "base.Validate"} {
		if got := ix.CSharpBaseName(3, "Shop.Api.OrdersController.Post", base, csharpUsings("Shop.Orders")); got != base {
			t.Errorf("CSharpBaseName(%q) = %q, want unchanged", base, got)
		}
	}
	if got := ix.CSharpBaseName(42, "Shop.Api.X", "Validator", csharpUsings("Shop.Orders")); got != "Validator" {
		t.Errorf("non-C# source rewritten to %q", got)
	}
	if !ix.IsCSharpFile(3) || ix.IsCSharpFile(42) {
		t.Error("IsCSharpFile")
	}
}

// A base class written by its simple name is qualified through the same
// lookup, which is what the inherited-method walk is keyed by.
func TestCSharpBaseNameQualifiesThroughUsings(t *testing.T) {
	ix := resolve.NewIndex(csharpRefs())
	if got := ix.CSharpBaseName(3, "Shop.Api.OrdersController", "Validator", csharpUsings("Shop.Users")); got != "Shop.Users.Validator" {
		t.Errorf("got %q", got)
	}
}

func shapesRefs() []model.SymbolRef {
	return []model.SymbolRef{
		{ID: 1, Qualified: "Bit.Core.Settings.GlobalSettings", Kind: model.KindClass, FileID: 1, Path: "src/Core/GlobalSettings.cs", Language: "csharp"},
		{ID: 2, Qualified: "Grand.Web.Models.ShipmentDetailsModel", Kind: model.KindClass, FileID: 2, Path: "src/Web/ShipmentDetailsModel.cs", Language: "csharp"},
		{ID: 3, Qualified: "Grand.Web.Models.ShipmentDetailsModel.OrderModel", Kind: model.KindClass, FileID: 2, Path: "src/Web/ShipmentDetailsModel.cs", Language: "csharp"},
		{ID: 4, Qualified: "Grand.Web.Services.CatalogService", Kind: model.KindClass, FileID: 3, Path: "src/Web/CatalogService.cs", Language: "csharp"},
		{ID: 5, Qualified: "Grand.Web.Services.CatalogService.GetChildCategoryIds", Kind: model.KindMethod, FileID: 3, Path: "src/Web/CatalogService.cs", Language: "csharp"},
		{ID: 6, Qualified: "Grand.Web.Services.CatalogService.Prepare", Kind: model.KindMethod, FileID: 3, Path: "src/Web/CatalogService.cs", Language: "csharp"},
		// A query TYPE of the same name in another project: what the bare
		// name bound before the lane, though `X()` is never a construction.
		{ID: 7, Qualified: "Grand.Web.Features.GetChildCategoryIds", Kind: model.KindClass, FileID: 4, Path: "src/Features/GetChildCategoryIds.cs", Language: "csharp"},
		{ID: 8, Qualified: "Bit.Api.Tests.ReportTests.Run", Kind: model.KindMethod, FileID: 5, Path: "src/Api/ReportTests.cs", Language: "csharp"},
		{ID: 9, Qualified: "Grand.Web.Handlers.GetShipmentHandler.Handle", Kind: model.KindMethod, FileID: 6, Path: "src/Web/GetShipmentHandler.cs", Language: "csharp"},
	}
}

// A type written with part of its namespace binds from an enclosing namespace.
func TestCSharpPartlyQualifiedNameBindsFromAnEnclosingNamespace(t *testing.T) {
	ix := resolve.NewIndex(shapesRefs())
	mustBind(t, ix, csharpCall("Core.Settings.GlobalSettings", "Bit.Api.Tests.ReportTests.Run", 5), 1)
}

// A nested type written through its outer type binds through a using.
func TestCSharpNestedTypeBindsThroughItsOuterType(t *testing.T) {
	ix := resolve.NewIndex(shapesRefs())
	mustBind(t, ix, csharpCall("ShipmentDetailsModel.OrderModel", "Grand.Web.Handlers.GetShipmentHandler.Handle", 6, "Grand.Web.Models"), 3)
}

// A bare call is the enclosing class's own method, never a same-named type
// elsewhere; a namespace never declares a method.
func TestCSharpBareCallBindsTheClassOwnMethod(t *testing.T) {
	ix := resolve.NewIndex(shapesRefs())
	mustBind(t, ix, csharpCall("GetChildCategoryIds", "Grand.Web.Services.CatalogService.Prepare", 3, "Grand.Web.Features"), 5)
	// A namespace never declares a method: a method-kinded symbol sitting at
	// namespace level (`Grand.Web.Handlers.Prepare`) is not what a bare call
	// from a class in that namespace means.
	ns := resolve.NewIndex(append(shapesRefs(), model.SymbolRef{ID: 30, Qualified: "Grand.Web.Handlers.Prepare",
		Kind: model.KindMethod, FileID: 7, Path: "src/Web/Odd.cs", Language: "csharp"}))
	if r, ok := ns.Resolve(csharpCall("Prepare", "Grand.Web.Handlers.GetShipmentHandler.Handle", 6)); ok && r.SymbolID == 30 && r.Confidence == 1.0 {
		t.Error("a bare call bound a namespace-level method at full confidence")
	}
}

func importRefs() []model.SymbolRef {
	return []model.SymbolRef{
		{ID: 1, Qualified: "Bit.Core.Settings.GlobalSettings", Kind: model.KindClass, FileID: 1, Path: "src/Core/Settings/GlobalSettings.cs", Language: "csharp"},
		{ID: 2, Qualified: "Bit.Test.Common.AutoFixture.GlobalSettings", Kind: model.KindClass, FileID: 2, Path: "src/Common/AutoFixture/GlobalSettings.cs", Language: "csharp"},
		{ID: 3, Qualified: "Bit.Core.Validation.ValidationResultHelpers", Kind: model.KindClass, FileID: 3, Path: "src/Core/Validation/Helpers.cs", Language: "csharp"},
		{ID: 4, Qualified: "Bit.Core.Validation.ValidationResultHelpers.Valid", Kind: model.KindMethod, FileID: 3, Path: "src/Core/Validation/Helpers.cs", Language: "csharp"},
		{ID: 5, Qualified: "Bit.Core.Collections.CollectionAccessSelection.Valid", Kind: model.KindMethod, FileID: 4, Path: "src/Core/Collections/Selection.cs", Language: "csharp"},
		{ID: 6, Qualified: "Bit.Core.Billing.PricingClient.Run", Kind: model.KindMethod, FileID: 5, Path: "src/Core/Billing/PricingClient.cs", Language: "csharp"},
	}
}

// bitwarden's PricingClientTests: a plain using brings in one GlobalSettings,
// an alias names another. The alias wins, as in C#.
func TestCSharpAliasBeatsAPlainUsing(t *testing.T) {
	ix := resolve.NewIndex(importRefs())
	usings := []string{"Bit.Test.Common.AutoFixture", "GlobalSettings=Bit.Core.Settings.GlobalSettings"}
	mustBind(t, ix, csharpCall("GlobalSettings", "Bit.Core.Billing.PricingClient.Run", 5, usings...), 1)
	// An alias for a namespace rewrites the qualifier.
	mustBind(t, ix, csharpCall("Cfg.GlobalSettings", "Bit.Core.Billing.PricingClient.Run", 5, "Cfg=Bit.Core.Settings"), 1)
	// An alias names a namespace without importing it: a bare type from it
	// stays unbound, as the C# compiler would leave it.
	if r, ok := ix.Resolve(csharpCall("GlobalSettings", "Bit.Core.Billing.PricingClient.Run", 5, "Cfg=Bit.Core.Settings")); ok && r.Confidence == 1.0 {
		t.Errorf("an alias imported its namespace: bound id=%d", r.SymbolID)
	}
}

// `using static` makes a type's methods callable bare.
func TestCSharpStaticUsingBindsABareCall(t *testing.T) {
	ix := resolve.NewIndex(importRefs())
	mustBind(t, ix, csharpCall("Valid", "Bit.Core.Billing.PricingClient.Run", 5, "static Bit.Core.Validation.ValidationResultHelpers"), 4)
	// A plain using of the same type's namespace imports no method.
	if r, ok := ix.Resolve(csharpCall("Valid", "Bit.Core.Billing.PricingClient.Run", 5, "Bit.Core.Validation")); ok && r.Confidence == 1.0 {
		t.Errorf("a plain using bound the bare call to id=%d", r.SymbolID)
	}
}

// A constructor is indexed as Type.Type. `new GlobalSettings()` beside
// `using static ...GlobalSettings` (bitwarden's NotificationHubPoolTests) and
// `new Node()` inside class Node both mean the class, never the constructor.
func TestCSharpConstructorIsNeverABareCallTarget(t *testing.T) {
	refs := append(importRefs(),
		model.SymbolRef{ID: 20, Qualified: "Bit.Core.Settings.GlobalSettings.GlobalSettings", Kind: model.KindMethod, FileID: 1, Path: "src/Core/Settings/GlobalSettings.cs", Language: "csharp"},
		model.SymbolRef{ID: 21, Qualified: "Bit.Core.Tree.Node", Kind: model.KindClass, FileID: 6, Path: "src/Core/Tree/Node.cs", Language: "csharp"},
		model.SymbolRef{ID: 22, Qualified: "Bit.Core.Tree.Node.Node", Kind: model.KindMethod, FileID: 6, Path: "src/Core/Tree/Node.cs", Language: "csharp"},
		model.SymbolRef{ID: 23, Qualified: "Bit.Core.Tree.Node.Split", Kind: model.KindMethod, FileID: 6, Path: "src/Core/Tree/Node.cs", Language: "csharp"},
	)
	ix := resolve.NewIndex(refs)
	mustBind(t, ix, csharpCall("GlobalSettings", "Bit.Core.Billing.PricingClient.Run", 5,
		"Bit.Core.Settings", "static Bit.Core.Settings.GlobalSettings"), 1)
	mustBind(t, ix, csharpCall("Node", "Bit.Core.Tree.Node.Split", 6), 21)
}

// Decision 0003's second clause at the leaf fallback: a C# call on a type the
// index does not hold (`id.ToString()` on a Guid, `ids.Select(...)`) and a
// common method name binds no same-named method elsewhere. Any other name
// keeps the demoted leaf guess.
func TestCSharpCommonNameOnAnUnknownTypeBindsNothing(t *testing.T) {
	refs := append(csharpRefs(),
		model.SymbolRef{ID: 11, Qualified: "Shop.Users.Scope.ToString", Kind: model.KindMethod, FileID: 2, Path: "src/Users/Scope.cs", Language: "csharp"})
	ix := resolve.NewIndex(refs)
	if r, ok := ix.Resolve(csharpCall("Guid.ToString", "Shop.Api.OrdersController.Post", 3)); ok {
		t.Fatalf("Guid.ToString bound id=%d at %v; a common name on an unknown type binds nothing", r.SymbolID, r.Confidence)
	}
	r, ok := ix.Resolve(csharpCall("Engine.Validate", "Shop.Api.OrdersController.Post", 3))
	if !ok || r.Confidence > 0.3 {
		t.Fatalf("Engine.Validate: ok=%v conf=%v, want the demoted leaf guess", ok, r.Confidence)
	}
}
