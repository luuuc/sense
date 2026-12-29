package scan_test

import (
	"fmt"
	"slices"
	"testing"
)

// A Spring service calls an injected interface, one bean implements it, and
// an unrelated class declares a method of the same name.
var javaShop = map[string]string{
	"src/main/java/shop/PaymentGateway.java": `public interface PaymentGateway { void charge(long cents); }`,
	"src/main/java/shop/StripeGateway.java": `@Service
public class StripeGateway implements PaymentGateway {
  public void charge(long cents) { }
}`,
	"src/main/java/shop/Meter.java": `public class Meter { public void charge(long amps) { } }`,
	"src/main/java/shop/Order.java": `public class Order { public long total() { return 1; } }`,
	"src/main/java/shop/OrderService.java": `@Service
public class OrderService extends BaseService {
  private final PaymentGateway payments;
  public OrderService(PaymentGateway payments, Meter meter) { super(meter); this.payments = payments; }
  public void place(Order o) { payments.charge(o.total()); this.audit(); }
}`,
	"src/main/java/shop/BaseService.java": `public class BaseService { BaseService(Meter meter) { } protected void audit() { } }`,
}

func TestJavaCallsBindThroughTheDeclaredType(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, javaShop)
	mustScan(t, root)
	db := openSnapshotDB(t, root)

	rows, err := db.Query(`
		SELECT s.qualified, e.kind, d.qualified, e.confidence FROM sense_edges e
		JOIN sense_symbols s ON s.id = e.source_id
		JOIN sense_symbols d ON d.id = e.target_id
		WHERE e.kind IN ('calls', 'composes') AND s.qualified LIKE 'OrderService%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var src, kind, dst string
		var confidence float64
		if err := rows.Scan(&src, &kind, &dst, &confidence); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %s %s %.1f", src, kind, dst, confidence))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	want := []string{
		"OrderService composes Meter 1.0",
		"OrderService composes PaymentGateway 1.0",
		"OrderService.place calls BaseService.audit 1.0",
		"OrderService.place calls Order.total 1.0",
		"OrderService.place calls PaymentGateway.charge 1.0",
	}
	if !slices.Equal(got, want) {
		t.Errorf("edges out of OrderService:\n got %q\nwant %q", got, want)
	}
}
