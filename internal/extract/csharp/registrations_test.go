package csharp

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// A registration names its types only as type arguments: the container builds
// them, so nothing calls them. `Add*<...>()` and `TryAdd*<...>()` reference
// each type they name, which makes a registered implementation reachable and
// answers "where is this registered?".
func TestRegistrationsReferenceTheirTypes(t *testing.T) {
	em := mustRun(t, `
public class Startup
{
    public void ConfigureServices(IServiceCollection services)
    {
        services.AddScoped<IOrderService, OrderService>();
        services.TryAddSingleton<Clock>();
        services.AddHostedService<CleanupWorker>();
        services.AddDbContext<Shop.Data.ShopContext>(o => o.UseSqlServer());
        services.AddScoped<List<int>>();
        services.AddSingleton<global::Shop.Billing.Invoicer>();
        services.AddSingleton<string>("tenant");
        var all = items.Select<Order, int>(o => o.Id);
        services.AddScoped(typeof(IFoo), typeof(Foo));
    }
}
`)
	for _, typ := range []string{"IOrderService", "OrderService", "Clock", "CleanupWorker", "Shop.Data.ShopContext", "List", "Shop.Billing.Invoicer"} {
		e := em.edge(t, model.EdgeReferences, "Startup.ConfigureServices", typ)
		if e.Confidence != extract.ConfidenceStatic {
			t.Errorf("%s confidence = %v, want %v", typ, e.Confidence, extract.ConfidenceStatic)
		}
	}
	for _, typ := range []string{"Order", "int", "string", "", "IFoo", "Foo", "Billing.Invoicer"} {
		em.noEdge(t, model.EdgeReferences, "Startup.ConfigureServices", typ)
	}
}

// An emitter error on a registration stops the walk.
func TestRegistrationEmitErrorStopsTheWalk(t *testing.T) {
	src := `public class S { void C() { services.AddScoped<IFoo, Foo>(); } }`
	w := &walker{source: []byte(src), emit: &errAfter{after: 0}, synthetics: map[string]bool{}}
	if err := w.walk(parse(t, src).RootNode(), nil, nil); err == nil {
		t.Error("error swallowed")
	}
}
