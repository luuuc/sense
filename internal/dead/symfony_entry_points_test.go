package dead_test

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/dead"
	"github.com/luuuc/sense/internal/scan"
)

// Symfony calls these methods itself, so none may be reported dead. A listener
// of a class is linked to it and not listed at all; the others have no sender
// in the repo and are listed to verify, under their class when nothing uses it.
func TestSymfonyEntryPointsAreNotDead(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "composer.json"), `{"require": {"symfony/framework-bundle": "^7.0"}}`)
	writeFile(t, filepath.Join(root, "src", "App.php"), `<?php
namespace App;
use App\Event\Placed;
use Symfony\Component\HttpKernel\KernelEvents;
class ShopController { #[Route('/shop')] public function show() { return new Basket(); } }
class Basket {}
#[AsCommand('app:ship')] class ShipCommand { protected function execute(): int { return 0; } }
class ShopSubscriber implements EventSubscriberInterface {
    public static function getSubscribedEvents(): array {
        return [KernelEvents::REQUEST => 'onRequest', 'kernel.response' => 'onResponse', Placed::class => 'onPlaced'];
    }
    public function onRequest() {}
    public function onResponse() {}
    public function onPlaced(Placed $event) {}
    public function neverSubscribed() {}
}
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
	for qualified, verdict := range found {
		if verdict == dead.VerdictDead {
			t.Errorf("%s reported dead", qualified)
		}
		if strings.HasPrefix(qualified, "symfony-dispatch:") {
			t.Errorf("%s is plumbing, not a finding", qualified)
		}
	}
	for _, called := range []string{`App\ShopController`, `App\ShipCommand`, `App\ShopSubscriber\onRequest`, `App\ShopSubscriber\onResponse`, `App\ShopSubscriber\neverSubscribed`} {
		if _, ok := found[called]; !ok {
			t.Errorf("%s has no caller and is missing from the list to verify", called)
		}
	}
	// An application's methods are not the public API of a library.
	for _, f := range result.Findings {
		if f.Reason != nil && f.Reason.Code == dead.ReasonExportedAPI {
			t.Errorf("%s reported as a library's public API", f.Symbol.Qualified)
		}
	}
	if v, ok := found[`App\ShopSubscriber\onPlaced`]; ok {
		t.Errorf("onPlaced is reached through its event, reported %s", v)
	}
}
