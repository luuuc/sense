package dead_test

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/dead"
	"github.com/luuuc/sense/internal/scan"
)

// A C# implementation the container builds is named only in its registration.
// The registration's reference keeps it out of the dead-code list; a class
// nothing registers or calls stays in it.
func TestCSharpRegisteredTypesAreNotDead(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "Startup.cs"), `namespace Shop;

public class Startup
{
    public void ConfigureServices(IServiceCollection services)
    {
        services.AddScoped<IOrderService, OrderService>();
        services.AddHostedService<CleanupWorker>();
    }
}
`)
	writeFile(t, filepath.Join(root, "Services.cs"), `namespace Shop;

public interface IOrderService { void Place(); }

public class OrderService : IOrderService { public void Place() {} }

public class CleanupWorker { }

public class Orphan { }
`)
	ctx := context.Background()
	if _, err := scan.Run(ctx, scan.Options{Root: root, Output: &bytes.Buffer{}, Warnings: io.Discard}); err != nil {
		t.Fatalf("scan.Run: %v", err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	result, err := dead.FindDead(ctx, db, dead.Options{})
	if err != nil {
		t.Fatalf("FindDead: %v", err)
	}
	found := verdictByQualified(result)
	for _, registered := range []string{"Shop.OrderService", "Shop.CleanupWorker"} {
		if v, ok := found[registered]; ok {
			t.Errorf("registered %s reported %s", registered, v)
		}
	}
	if _, ok := found["Shop.Orphan"]; !ok {
		t.Errorf("Shop.Orphan is never registered or called; findings %v", found)
	}
}
