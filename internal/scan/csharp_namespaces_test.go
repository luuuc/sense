package scan_test

import "testing"

// grandnode2's shape: file-scoped namespaces, two `Validator` types of one name
// in different namespaces, and a service interface whose method is declared on
// a base interface in a third namespace. The controller's usings say which
// Validator it means; the inherited call must climb to the namespaced base.
var csharpNamespaces = map[string]string{
	"src/Orders/Validator.cs": `namespace Shop.Orders;

public class Validator
{
    public void Validate() {}
}
`,
	"src/Users/Validator.cs": `namespace Shop.Users;

public class Validator
{
    public void Validate() {}
}
`,
	"src/Core/IEntityService.cs": `namespace Shop.Core;

public interface IEntityService
{
    void Audit();
}
`,
	"src/Orders/IOrderService.cs": `using Shop.Core;

namespace Shop.Orders;

public interface IOrderService : IEntityService
{
    void Place();
}
`,
	"src/Api/OrdersController.cs": `using Shop.Orders;

namespace Shop.Api;

public class OrdersController
{
    private readonly IOrderService _orders;
    private readonly Validator _validator;

    public void Post()
    {
        _validator.Validate();
        _orders.Place();
        _orders.Audit();
    }
}
`,
}

func TestCSharpNamespacesBindThroughUsings(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, csharpNamespaces)
	mustScan(t, root)
	db := openSnapshotDB(t, root)

	rows, err := db.Query(`
		SELECT d.qualified, e.confidence FROM sense_edges e
		JOIN sense_symbols s ON s.id = e.source_id
		JOIN sense_symbols d ON d.id = e.target_id
		WHERE s.qualified = 'Shop.Api.OrdersController.Post' AND e.kind = 'calls'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	got := map[string]float64{}
	for rows.Next() {
		var q string
		var c float64
		if err := rows.Scan(&q, &c); err != nil {
			t.Fatal(err)
		}
		got[q] = c
	}
	for _, want := range []string{
		"Shop.Orders.Validator.Validate", // the using picks Orders, never Users
		"Shop.Orders.IOrderService.Place",
		"Shop.Core.IEntityService.Audit", // inherited through a namespaced base
	} {
		if got[want] != 1.0 {
			t.Errorf("%s bound at %v, want 1.0; got %v", want, got[want], got)
		}
	}
	if _, wrong := got["Shop.Users.Validator.Validate"]; wrong || len(got) != 3 {
		t.Errorf("Post calls %v, want exactly the three above", got)
	}

	var holds int
	if err := db.QueryRow(`
		SELECT count(*) FROM sense_edges e
		JOIN sense_symbols s ON s.id = e.source_id
		JOIN sense_symbols d ON d.id = e.target_id
		WHERE s.qualified = 'Shop.Api.OrdersController' AND e.kind = 'composes'
		  AND d.qualified IN ('Shop.Orders.IOrderService', 'Shop.Orders.Validator')`).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if holds != 2 {
		t.Errorf("controller holds %d of its two namespaced members", holds)
	}
}
