package kotlin

import (
	"reflect"
	"testing"

	"github.com/luuuc/sense/internal/extract"
)

// A Kotlin file names its package once, and each import says how a simple
// name reaches a declaration: an explicit import maps its last segment (or
// its `as` alias) to the full name, a star import opens a whole package.
func TestFileScopeReadsPackageAndImports(t *testing.T) {
	src := `@file:JvmName("Orders")
package shop.orders

import shop.pay.PaymentGateway
import shop.pay.*
import shop.util.slugify as slug

class OrderService
`
	got := FileScope(parse(t, src).RootNode(), []byte(src))
	want := Scope{
		Package: "shop.orders",
		Imports: []extract.Using{
			{Target: "shop.pay.PaymentGateway", Alias: "PaymentGateway"},
			{Target: "shop.pay"},
			{Target: "shop.util.slugify", Alias: "slug"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("FileScope = %+v, want %+v", got, want)
	}
}

// A script or a file with no package header lives in the root package.
func TestFileScopeWithoutPackageIsTheRoot(t *testing.T) {
	src := "fun main() {}"
	if got := FileScope(parse(t, src).RootNode(), []byte(src)); !reflect.DeepEqual(got, Scope{}) {
		t.Errorf("FileScope = %+v, want the empty scope", got)
	}
	if got := FileScope(nil, nil); !reflect.DeepEqual(got, Scope{}) {
		t.Errorf("FileScope(nil) = %+v", got)
	}
}

// The scope's emitter qualifies symbols and edge sources with the package
// and carries the imports on every edge, then the file's own package: Kotlin
// opens it like a star import, which is how an extension on a library type
// (`fun Application.module()`, whose scope names no repo class) still finds
// its package's classes. A root-package file adds nothing.
func TestScopeEmitterQualifiesWithThePackage(t *testing.T) {
	em := &rec{}
	s := Scope{Package: "shop.orders", Imports: []extract.Using{{Target: "shop.pay"}}}
	wrapped := s.Emitter(em)
	if err := wrapped.Symbol(extract.EmittedSymbol{Qualified: "Order.total", ParentQualified: "Order"}); err != nil {
		t.Fatal(err)
	}
	if err := wrapped.Edge(extract.EmittedEdge{SourceQualified: "OrderService.place", TargetQualified: "PaymentGateway.charge"}); err != nil {
		t.Fatal(err)
	}
	if sym := em.symbols[0]; sym.Qualified != "shop.orders.Order.total" || sym.ParentQualified != "shop.orders.Order" {
		t.Errorf("symbol = %+v", sym)
	}
	if e := em.edges[0]; e.SourceQualified != "shop.orders.OrderService.place" || e.TargetQualified != "PaymentGateway.charge" ||
		!reflect.DeepEqual(e.Usings, []extract.Using{{Target: "shop.pay"}, {Target: "shop.orders"}}) {
		t.Errorf("edge = %+v", e)
	}
	root := &rec{}
	if err := (Scope{}).Emitter(root).Edge(extract.EmittedEdge{SourceQualified: "main", TargetQualified: "f"}); err != nil {
		t.Fatal(err)
	}
	if u := root.edges[0].Usings; len(u) != 0 {
		t.Errorf("root-package usings = %+v, want none", u)
	}
}
