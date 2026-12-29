package scan_test

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/scan/scantest"
)

// grandnode2's mediator shape: a request with one handler, a notification
// with two handlers in two files (one in a block namespace, one written with
// its qualified base), and an open generic pipeline handler that handles no
// message in particular. The controller sends and publishes literal messages.
var csharpMediator = map[string]string{
	"src/Orders/Messages.cs": `namespace Shop.Orders.Messages;

public class PlaceOrder : IRequest<bool> {}
public class OrderPlaced : INotification {}
`,
	"src/Orders/Handlers/PlaceOrderHandler.cs": `using Shop.Orders.Messages;

namespace Shop.Orders.Handlers;

public class PlaceOrderHandler : IRequestHandler<PlaceOrder, bool>
{
    public Task<bool> Handle(PlaceOrder request, CancellationToken ct) => Task.FromResult(true);
}
`,
	"src/Mail/EmailOnOrderPlaced.cs": `using Shop.Orders.Messages;

namespace Shop.Mail
{
    public class EmailOnOrderPlaced : MediatR.INotificationHandler<OrderPlaced>
    {
        public Task Handle(OrderPlaced n, CancellationToken ct) => Task.CompletedTask;
    }
}
`,
	"src/Audit/AuditOnOrderPlaced.cs": `using Shop.Orders.Messages;

namespace Shop.Audit;

public class AuditOnOrderPlaced : INotificationHandler<OrderPlaced>
{
    public Task Handle(OrderPlaced n, CancellationToken ct) => Task.CompletedTask;
}
`,
	"src/Core/LoggingHandler.cs": `namespace Shop.Core;

public class LoggingHandler<TReq> : IRequestHandler<TReq, bool>
{
    public Task<bool> Handle(TReq request, CancellationToken ct) => Task.FromResult(true);
}
`,
	"src/Api/OrdersController.cs": `using Shop.Orders.Messages;

namespace Shop.Api;

public class OrdersController
{
    private readonly IMediator _mediator;

    public async Task Post(PlaceOrder cmd)
    {
        await _mediator.Send(new PlaceOrder());
        await _mediator.Publish(new OrderPlaced { });
        await _mediator.Send(cmd);
    }
}
`,
}

// A literal Send or Publish reaches every handler of that message through one
// mediator:<Message> hop, at convention confidence on both edges.
func TestCSharpMediatorSendReachesItsHandlers(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, csharpMediator)
	mustScan(t, root)
	db := openSnapshotDB(t, root)

	rows, err := db.Query(`
		SELECT h.qualified, e1.confidence, e2.confidence FROM sense_edges e1
		JOIN sense_symbols s ON s.id = e1.source_id
		JOIN sense_symbols m ON m.id = e1.target_id AND m.qualified LIKE 'mediator:%'
		JOIN sense_edges e2 ON e2.source_id = m.id AND e2.kind = 'calls'
		JOIN sense_symbols h ON h.id = e2.target_id
		WHERE s.qualified = 'Shop.Api.OrdersController.Post' AND e1.kind = 'calls'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var q string
		var c1, c2 float64
		if err := rows.Scan(&q, &c1, &c2); err != nil {
			t.Fatal(err)
		}
		if c1 != 0.9 || c2 != 0.9 {
			t.Errorf("%s reached at %v then %v, want 0.9 both", q, c1, c2)
		}
		got = append(got, q)
	}
	sort.Strings(got)
	want := []string{
		"Shop.Audit.AuditOnOrderPlaced.Handle",
		"Shop.Mail.EmailOnOrderPlaced.Handle",
		"Shop.Orders.Handlers.PlaceOrderHandler.Handle",
	}
	if len(got) != len(want) {
		t.Fatalf("Post reaches %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Post reaches %v, want %v", got, want)
		}
	}

	var open int
	if err := db.QueryRow(`SELECT count(*) FROM sense_symbols WHERE qualified = 'mediator:TReq'`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 0 {
		t.Errorf("an open generic handler registered mediator:TReq")
	}
}

// The controller's text does not change when a message gets one more handler, or
// loses one, but its links do.
func TestAMessageReachesAHandlerAddedByAnUpdate(t *testing.T) {
	useFakeEmbedder(t)
	const added = "src/Sms/SmsOnOrderPlaced.cs"
	tree := &randomTree{t: t, repo: scantest.NewRepo(t, csharpMediator)}
	tree.repo.Write(".sense/config.yml", "ignore: []\n")
	tree.updateByScan()
	links := func() int {
		n := 0
		for _, line := range tree.dump(".sense") {
			if strings.HasPrefix(line, "link calls src/Api/OrdersController.cs") && strings.Contains(line, "mediator:") {
				n++
			}
		}
		return n
	}
	before := links()
	check := func(what string, want int) {
		t.Helper()
		tree.updateByScan()
		if got := links(); got != want {
			t.Errorf("%s: %d mediator links, want %d", what, got, want)
		}
		if diff := diffLines(tree.rebuilt(), tree.dump(".sense")); len(diff) > 0 {
			t.Errorf("%s: differs from a rebuild:\n  %s", what, strings.Join(diff, "\n  "))
		}
	}
	tree.repo.Write(added, strings.ReplaceAll(csharpMediator["src/Audit/AuditOnOrderPlaced.cs"], "Audit", "Sms"))
	check("a handler more", before+1)
	if err := os.Remove(filepath.Join(tree.repo.Root, added)); err != nil {
		t.Fatal(err)
	}
	check("a handler less", before)
}
