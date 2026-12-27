package langspec

import (
	"errors"
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// The registered Java extractor runs both passes, and a call has one owner.
func TestJavaRegisteredExtractorRunsBothPasses(t *testing.T) {
	src := `import shop.pay.PaymentGateway;
class OrderService extends BaseService {
  private final PaymentGateway payments;
  void place() { payments.charge(); }
}`
	em := &edgeEmitter{}
	runReal(t, "java", ".java", src, em)

	var names []string
	for _, s := range em.symbols {
		names = append(names, s.Qualified)
	}
	for _, want := range []string{"OrderService", "OrderService.place"} {
		if !contains(names, want) {
			t.Errorf("generic pass lost symbol %q, got %v", want, names)
		}
	}
	for _, w := range []extract.EmittedEdge{
		{SourceQualified: "OrderService", TargetQualified: "BaseService", Kind: model.EdgeInherits},
		{SourceQualified: "OrderService", TargetQualified: "PaymentGateway", Kind: model.EdgeComposes},
		{SourceQualified: "OrderService.place", TargetQualified: "PaymentGateway.charge", Kind: model.EdgeCalls},
		{SourceQualified: "", TargetQualified: "shop.pay.PaymentGateway", Kind: model.EdgeImports},
	} {
		if !hasEdge(em.edges, w) {
			t.Errorf("missing %s edge %q -> %q in %v", w.Kind, w.SourceQualified, w.TargetQualified, em.edges)
		}
	}
	for _, e := range em.edges {
		if e.TargetQualified == "payments.charge" {
			t.Errorf("a call has two owners: the generic pass still emits %v", e)
		}
	}
	if h, ok := extract.ForExtension(".java").(interface{ HarvestsMentions() bool }); !ok || !h.HarvestsMentions() {
		t.Error("Java no longer harvests mentions, so nothing in it can be proved dead")
	}
}

// A failure in the generic pass stops before the walker runs, and an
// unparsed file is empty.
func TestJavaGenericPassErrorStopsTheWalker(t *testing.T) {
	src := `class C { Foo foo; }`
	ex := extract.ForExtension(".java")
	em := &symbolErrEmitter{}
	if err := ex.Extract(parse(t, ex.Grammar(), src), []byte(src), "C.java", em); !errors.Is(err, errSymbol) {
		t.Fatalf("Extract err = %v, want errSymbol", err)
	}
	if len(em.edges) != 0 {
		t.Errorf("the walker ran after a failed generic pass: %v", em.edges)
	}
	if err := ex.Extract(nil, nil, "C.java", em); err != nil {
		t.Errorf("nil tree: %v", err)
	}
}
