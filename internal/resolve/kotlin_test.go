package resolve_test

import (
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

// Two `PaymentGateway`s in two packages, a service calling one, a class and
// a top-level function in the service's own package, an imported function,
// a repo class named like a default import, and a `map` method a stdlib
// call must never reach.
func kotlinRefs() []model.SymbolRef {
	return []model.SymbolRef{
		{ID: 1, Qualified: "shop.pay.PaymentGateway", Kind: model.KindClass, FileID: 1, Path: "pay/PaymentGateway.kt", Language: "kotlin"},
		{ID: 2, Qualified: "shop.pay.PaymentGateway.charge", Kind: model.KindMethod, FileID: 1, Path: "pay/PaymentGateway.kt", Language: "kotlin"},
		{ID: 3, Qualified: "shop.billing.PaymentGateway", Kind: model.KindClass, FileID: 2, Path: "billing/PaymentGateway.kt", Language: "kotlin"},
		{ID: 4, Qualified: "shop.billing.PaymentGateway.charge", Kind: model.KindMethod, FileID: 2, Path: "billing/PaymentGateway.kt", Language: "kotlin"},
		{ID: 5, Qualified: "shop.orders.OrderService.place", Kind: model.KindMethod, FileID: 3, Path: "orders/OrderService.kt", Language: "kotlin"},
		{ID: 6, Qualified: "shop.orders.OrderService", Kind: model.KindClass, FileID: 3, Path: "orders/OrderService.kt", Language: "kotlin"},
		{ID: 7, Qualified: "shop.orders.Order", Kind: model.KindClass, FileID: 4, Path: "orders/Order.kt", Language: "kotlin"},
		{ID: 8, Qualified: "shop.orders.helper", Kind: model.KindFunction, FileID: 4, Path: "orders/Order.kt", Language: "kotlin"},
		{ID: 9, Qualified: "shop.util.slugify", Kind: model.KindFunction, FileID: 5, Path: "util/Strings.kt", Language: "kotlin"},
		{ID: 10, Qualified: "other.Result", Kind: model.KindClass, FileID: 6, Path: "other/Result.kt", Language: "kotlin"},
		{ID: 11, Qualified: "shop.orders.OrderService.Line", Kind: model.KindClass, FileID: 3, Path: "orders/OrderService.kt", Language: "kotlin"},
		{ID: 12, Qualified: "shop.orders.OrderService.audit", Kind: model.KindMethod, FileID: 3, Path: "orders/OrderService.kt", Language: "kotlin"},
		{ID: 13, Qualified: "other.Things.map", Kind: model.KindMethod, FileID: 6, Path: "other/Result.kt", Language: "kotlin"},
		{ID: 14, Qualified: "shop.orders.Order.total", Kind: model.KindMethod, FileID: 4, Path: "orders/Order.kt", Language: "kotlin"},
		{ID: 15, Qualified: "Script", Kind: model.KindClass, FileID: 7, Path: "Script.kt", Language: "kotlin"},
		{ID: 16, Qualified: "PaymentGateway.charge", Kind: model.KindMethod, FileID: 8, Path: "Gateway.cs", Language: "csharp"},
		{ID: 17, Qualified: "main", Kind: model.KindFunction, FileID: 7, Path: "Script.kt", Language: "kotlin"},
	}
}

const kotlinSource = "shop.orders.OrderService.place"

func kotlinReq(kind model.EdgeKind, target string, imports ...string) resolve.Request {
	return resolve.Request{
		Target: target, Kind: kind, SourceFileID: 3,
		SourceQualified: kotlinSource, SourceParentQualified: "shop.orders.OrderService",
		BaseConfidence: 1.0, Usings: kotlinImports(imports...),
	}
}

// kotlinImports reads imports written as in source: "a.b.C", "a.b.*" or
// "a.b.c as d".
func kotlinImports(written ...string) []extract.Using {
	var out []extract.Using
	for _, w := range written {
		if pkg, ok := strings.CutSuffix(w, ".*"); ok {
			out = append(out, extract.Using{Target: pkg})
			continue
		}
		target, alias, ok := strings.Cut(w, " as ")
		if !ok {
			alias = target[strings.LastIndex(target, ".")+1:]
		}
		out = append(out, extract.Using{Target: target, Alias: alias})
	}
	return out
}

// An explicit import, renamed or not, picks which of two same-named types
// or which function a written name means.
func TestKotlinExplicitImportPicks(t *testing.T) {
	ix := resolve.NewIndex(kotlinRefs())
	mustBind(t, ix, kotlinReq(model.EdgeCalls, "PaymentGateway.charge", "shop.pay.PaymentGateway"), 2)
	mustBind(t, ix, kotlinReq(model.EdgeCalls, "PaymentGateway.charge", "shop.billing.PaymentGateway"), 4)
	mustBind(t, ix, kotlinReq(model.EdgeComposes, "PaymentGateway", "shop.billing.PaymentGateway"), 3)
	mustBind(t, ix, kotlinReq(model.EdgeCalls, "slug", "shop.util.slugify as slug"), 9)
}

// A star import opens a package; an explicit import beats it, and two star
// imports that both declare the name are not a pick.
func TestKotlinStarImports(t *testing.T) {
	ix := resolve.NewIndex(kotlinRefs())
	mustBind(t, ix, kotlinReq(model.EdgeCalls, "PaymentGateway.charge", "shop.billing.*"), 4)
	mustBind(t, ix, kotlinReq(model.EdgeCalls, "PaymentGateway.charge", "shop.billing.*", "shop.pay.PaymentGateway"), 2)
	r, ok := ix.Resolve(kotlinReq(model.EdgeCalls, "PaymentGateway.charge", "shop.pay.*", "shop.billing.*"))
	if ok && r.Confidence == 1.0 && !r.Ambiguous {
		t.Fatalf("two star imports bound id=%d at full confidence", r.SymbolID)
	}
}

// The file's own package needs no import, for a type, an extension on it and
// a top-level function; a nested type and an own method are found through
// the enclosing class first. A root-package file binds its root names.
func TestKotlinOwnPackageAndEnclosingClass(t *testing.T) {
	ix := resolve.NewIndex(kotlinRefs())
	mustBind(t, ix, kotlinReq(model.EdgeComposes, "Order"), 7)
	mustBind(t, ix, kotlinReq(model.EdgeCalls, "Order.total"), 14)
	mustBind(t, ix, kotlinReq(model.EdgeCalls, "helper"), 8)
	mustBind(t, ix, kotlinReq(model.EdgeCalls, "Line"), 11)
	mustBind(t, ix, kotlinReq(model.EdgeCalls, "audit"), 12)
	root := resolve.Request{Target: "Script", Kind: model.EdgeCalls, SourceFileID: 7, SourceQualified: "main", BaseConfidence: 1.0}
	mustBind(t, ix, root, 15)
}

// An extension on a library type (`fun Application.module()`) is qualified
// under a receiver the repo does not declare, so the outward walk stops there,
// short of the package; the file's own package, carried as a star import,
// still binds its classes.
func TestKotlinExtensionOnALibraryTypeFindsItsPackage(t *testing.T) {
	ix := resolve.NewIndex(kotlinRefs())
	req := kotlinReq(model.EdgeCalls, "Order.total", "shop.orders.*")
	req.SourceQualified, req.SourceParentQualified = "shop.orders.Application.module", "shop.orders.Application"
	mustBind(t, ix, req, 14)
}

// A name only Kotlin's default imports provide (kotlin.Result, a List) is
// the standard library's, never a same-named repo class in another package;
// an explicit import of the repo class still binds it.
func TestKotlinDefaultImportIsNotARepoClass(t *testing.T) {
	ix := resolve.NewIndex(kotlinRefs())
	for _, req := range []resolve.Request{
		kotlinReq(model.EdgeComposes, "Result"),
		kotlinReq(model.EdgeCalls, "Result.getOrNull"),
		kotlinReq(model.EdgeCalls, "List.map"),
	} {
		if r, ok := ix.Resolve(req); ok {
			t.Errorf("%s bound id=%d (conf %v): a default import is not a repo symbol", req.Target, r.SymbolID, r.Confidence)
		}
	}
	mustBind(t, ix, kotlinReq(model.EdgeComposes, "Result", "other.Result"), 10)
}

// Decision 0003 in the leaf fallback: a common name on a type no lane found
// binds nothing, while a rarer one still falls back below blast's floor.
func TestKotlinLeafRefusesCommonNames(t *testing.T) {
	ix := resolve.NewIndex(kotlinRefs())
	if r, ok := ix.Resolve(kotlinReq(model.EdgeCalls, "Things.map")); ok {
		t.Errorf("Things.map bound id=%d on its common name", r.SymbolID)
	}
	if r, ok := ix.Resolve(kotlinReq(model.EdgeCalls, "Gateway.charge")); !ok || r.Confidence >= 0.5 {
		t.Errorf("Gateway.charge = %+v ok=%v, want a fallback below the floor", r, ok)
	}
}

// What the lane leaves alone: `super.`, an import edge, and any other
// language.
func TestKotlinLaneLeavesOtherShapesAlone(t *testing.T) {
	ix := resolve.NewIndex(kotlinRefs())
	if r, ok := ix.Resolve(kotlinReq(model.EdgeCalls, "super.audit")); ok && r.Confidence == 1.0 {
		t.Error("super.audit was rewritten into the class's own package")
	}
	imp := kotlinReq(model.EdgeImports, "shop.pay.PaymentGateway")
	mustBind(t, ix, imp, 1)
	cs := resolve.Request{Target: "PaymentGateway.charge", Kind: model.EdgeCalls, SourceFileID: 8, SourceQualified: "X.Y", BaseConfidence: 1.0}
	mustBind(t, ix, cs, 16)
}

// A Kotlin base class is written by its simple name; the inherited-method
// walk needs it packaged, through the same lookup as any written name.
func TestKotlinBaseNameQualifiesThroughThePackage(t *testing.T) {
	ix := resolve.NewIndex(kotlinRefs())
	if got := ix.BaseName(3, "shop.orders.OrderService", "Order", nil); got != "shop.orders.Order" {
		t.Errorf("BaseName(Order) = %q", got)
	}
	if got := ix.BaseName(3, "shop.orders.OrderService", "PaymentGateway", kotlinImports("shop.billing.*")); got != "shop.billing.PaymentGateway" {
		t.Errorf("BaseName(PaymentGateway) = %q", got)
	}
}
