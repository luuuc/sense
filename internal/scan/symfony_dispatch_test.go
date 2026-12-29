package scan_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/scan/scantest"
)

// Mbin's shape: a controller calls a manager, the manager dispatches an event,
// a subscriber in another file hears it and queues a message, and a handler in
// a third file receives that. Two classes named CreateMessage, in and out, are
// kept apart by their namespace. A test listens too.
var symfonyApp = map[string]string{
	"src/Event/EntryCreated.php":        "<?php\nnamespace App\\Event;\nclass EntryCreated {}\n",
	"src/Message/In/CreateMessage.php":  "<?php\nnamespace App\\Message\\In;\nclass CreateMessage {}\n",
	"src/Message/Out/CreateMessage.php": "<?php\nnamespace App\\Message\\Out;\nclass CreateMessage {}\n",
	"src/Service/EntryManager.php": `<?php
namespace App\Service;
use App\Event\EntryCreated;
class EntryManager {
    public function __construct(private EventDispatcherInterface $dispatcher) {}
    public function create(): void { $event = new EntryCreated(); $this->dispatcher->dispatch($event); }
}
`,
	"src/EventSubscriber/EntrySubscriber.php": `<?php
namespace App\EventSubscriber;
use App\Event\EntryCreated;
use App\Message\Out\CreateMessage;
class EntrySubscriber implements EventSubscriberInterface {
    public function __construct(private MessageBusInterface $bus) {}
    public static function getSubscribedEvents(): array { return [EntryCreated::class => 'onCreated']; }
    public function onCreated(EntryCreated $event): void { $this->bus->dispatch(new CreateMessage()); }
}
`,
	"src/EventListener/CountListener.php": `<?php
namespace App\EventListener;
use App\Event\EntryCreated;
use Symfony\Component\EventDispatcher\Attribute\AsEventListener;
class CountListener {
    #[AsEventListener]
    public function count(EntryCreated $event): void {}
}
`,
	"src/MessageHandler/Out/CreateHandler.php": `<?php
namespace App\MessageHandler\Out;
use App\Message\Out\CreateMessage;
use Symfony\Component\Messenger\Attribute\AsMessageHandler;
#[AsMessageHandler]
class CreateHandler { public function __invoke(CreateMessage $message): void {} }
`,
	"src/MessageHandler/In/CreateHandler.php": `<?php
namespace App\MessageHandler\In;
use App\Message\In\CreateMessage;
use Symfony\Component\Messenger\Attribute\AsMessageHandler;
#[AsMessageHandler]
class CreateHandler { public function __invoke(CreateMessage $message): void {} }
`,
	"tests/SpyListenerTest.php": `<?php
namespace App\Tests;
use App\Event\EntryCreated;
use Symfony\Component\EventDispatcher\Attribute\AsEventListener;
class SpyListenerTest { #[AsEventListener] public function spy(EntryCreated $event): void {} }
`,
}

const sendersToReceivers = `
	SELECT s.qualified || ' > ' || r.qualified FROM sense_edges sent
	JOIN sense_symbols s ON s.id = sent.source_id
	JOIN sense_symbols m ON m.id = sent.target_id AND m.qualified LIKE 'symfony-dispatch:%'
	JOIN sense_edges got ON got.source_id = m.id AND got.kind = 'calls'
	JOIN sense_symbols r ON r.id = got.target_id
	WHERE sent.kind = 'calls' AND sent.confidence = 0.9 AND got.confidence = 0.9`

func TestSymfonyDispatchReachesItsReceivers(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, symfonyApp)
	mustScan(t, root)
	db := openSnapshotDB(t, root)
	rows, err := db.Query(sendersToReceivers)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var pair string
		if err := rows.Scan(&pair); err != nil {
			t.Fatal(err)
		}
		got = append(got, pair)
	}
	slices.Sort(got)
	want := []string{
		`App\EventSubscriber\EntrySubscriber\onCreated > App\MessageHandler\Out\CreateHandler\__invoke`,
		`App\Service\EntryManager\create > App\EventListener\CountListener\count`,
		`App\Service\EntryManager\create > App\EventSubscriber\EntrySubscriber\onCreated`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("sender > receiver\n got %q\nwant %q", got, want)
	}
}

// The manager's text does not change when its event gets one more listener, or
// loses one, but its links do.
func TestASymfonyEventReachesAListenerAddedByAnUpdate(t *testing.T) {
	useFakeEmbedder(t)
	const added = "src/EventListener/MailListener.php"
	tree := &randomTree{t: t, repo: scantest.NewRepo(t, symfonyApp)}
	tree.repo.Write(".sense/config.yml", "ignore: []\n")
	tree.updateByScan()
	links := func() int {
		n := 0
		for _, line := range tree.dump(".sense") {
			if strings.HasPrefix(line, "link calls src/Service/EntryManager.php") && strings.Contains(line, "symfony-dispatch:") {
				n++
			}
		}
		return n
	}
	check := func(what string, want int) {
		t.Helper()
		tree.updateByScan()
		if got := links(); got != want {
			t.Errorf("%s: %d links, want %d", what, got, want)
		}
		if diff := diffLines(tree.rebuilt(), tree.dump(".sense")); len(diff) > 0 {
			t.Errorf("%s: differs from a rebuild:\n  %s", what, strings.Join(diff, "\n  "))
		}
	}
	check("start", 2)
	tree.repo.Write(added, strings.ReplaceAll(symfonyApp["src/EventListener/CountListener.php"], "Count", "Mail"))
	check("a listener more", 3)
	if err := os.Remove(filepath.Join(tree.repo.Root, added)); err != nil {
		t.Fatal(err)
	}
	check("a listener less", 2)
}

// Most events are heard by nobody in the repo. Sending one leaves the link to
// the class it creates as sure as it was, on the line that creates it.
func TestASymfonyEventNobodyHearsAddsNoGuess(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"src/Event/Placed.php": "<?php\nnamespace App\\Event;\nclass Placed {}\n",
		"src/Shop.php": `<?php
namespace App;
use App\Event\Placed;
class Shop {
    public function place($d): void { $e = new Placed(); $d->dispatch($e); }
}
`,
	})
	mustScan(t, root)
	var got string
	if err := openSnapshotDB(t, root).QueryRow(`
		SELECT ifnull(group_concat(s.qualified || ' > ' || x.qualified || ' ' || e.confidence, '; '), '') FROM sense_edges e
		JOIN sense_symbols s ON s.id = e.source_id JOIN sense_symbols x ON x.id = e.target_id
		WHERE e.kind = 'calls'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := `App\Shop\place > App\Event\Placed 1.0`; got != want {
		t.Errorf("links %q, want %q", got, want)
	}
}
