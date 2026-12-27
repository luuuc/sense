package php

import (
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// symfonyLinks returns the edges that touch a symfony-dispatch:* symbol, as
// "source > target", sorted.
func symfonyLinks(t *testing.T, em *rec) []string {
	t.Helper()
	var out []string
	for _, e := range em.edges {
		if !extract.IsSyntheticQualified(e.SourceQualified) && !extract.IsSyntheticQualified(e.TargetQualified) {
			continue
		}
		if e.Kind != model.EdgeCalls || e.Confidence != extract.ConfidenceConvention {
			t.Errorf("%s > %s is %s at %v, want calls at %v", e.SourceQualified, e.TargetQualified, e.Kind, e.Confidence, extract.ConfidenceConvention)
		}
		out = append(out, e.SourceQualified+" > "+e.TargetQualified)
	}
	slices.Sort(out)
	return out
}

func wantLinks(t *testing.T, src string, want ...string) {
	t.Helper()
	got := symfonyLinks(t, mustRun(t, src))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("links\n got %q\nwant %q", got, want)
	}
}

const symfonyUses = `<?php
namespace App;
use App\Message\Ship;
use App\Message\Cancel;
use App\Event\Placed;
use App\Event\Refunded as MoneyBack;
use App\Event\StoreEvents;
use Symfony\Component\EventDispatcher\Attribute\AsEventListener;
use Symfony\Component\EventDispatcher\EventSubscriberInterface;
use Symfony\Component\HttpKernel\KernelEvents;
use Symfony\Component\Messenger\Attribute\AsMessageHandler;
use Symfony\Component\Messenger\Handler\MessageHandlerInterface;
`

func TestSymfonyMessageHandlers(t *testing.T) {
	const ship, cancel = `symfony-dispatch:App\Message\Ship`, `symfony-dispatch:App\Message\Cancel`
	for name, tc := range map[string]struct {
		src  string
		want []string
	}{
		"attribute on the class": {
			`#[AsMessageHandler] final class H { public function __invoke(Ship $m): void {} }`,
			[]string{ship + ` > App\H\__invoke`},
		},
		"attribute on the methods": {
			`class H { #[AsMessageHandler] public function ship(Ship $m) {} #[AsMessageHandler(priority: 5)] public function cancel(Cancel $m) {} public function other(Ship $m) {} }`,
			[]string{ship + ` > App\H\ship`, cancel + ` > App\H\cancel`},
		},
		"attribute that names the message and the method": {
			`#[AsMessageHandler(handles: Ship::class, method: 'run')] class H { public function run(object $m) {} public function __invoke(Cancel $m) {} }`,
			[]string{ship + ` > App\H\run`},
		},
		"interface": {
			`class H implements MessageHandlerInterface { public function __invoke(Ship $m) {} }`,
			[]string{ship + ` > App\H\__invoke`},
		},
		"attribute and interface give one link": {
			`#[AsMessageHandler] class H implements MessageHandlerInterface { public function __invoke(Ship $m) {} }`,
			[]string{ship + ` > App\H\__invoke`},
		},
		"union of messages": {
			`#[AsMessageHandler] class H { public function __invoke(Ship|Cancel $m) {} }`,
			[]string{ship + ` > App\H\__invoke`, cancel + ` > App\H\__invoke`},
		},
		"no message type": {
			`#[AsMessageHandler] class H { public function __invoke($m) {} } #[AsMessageHandler] class I { public function __invoke(object|int $m) {} } #[AsMessageHandler] class J { public function __invoke() {} } #[AsMessageHandler] class K {}`,
			nil,
		},
		"look-alikes": {
			`#[\Other\AsMessageHandler] class H { public function __invoke(Ship $m) {} } class I implements ShipMessageHandlerInterface { public function __invoke(Ship $m) {} } class J { public function __invoke(Ship $m) {} }`,
			nil,
		},
	} {
		t.Run(name, func(t *testing.T) { wantLinks(t, symfonyUses+tc.src, tc.want...) })
	}
}

func TestSymfonyEventListeners(t *testing.T) {
	const placed, back = `symfony-dispatch:App\Event\Placed`, `symfony-dispatch:App\Event\Refunded`
	for name, tc := range map[string]struct {
		src  string
		want []string
	}{
		"subscriber map, every way to write a method": {
			`class S implements EventSubscriberInterface {
  public static function getSubscribedEvents(): array {
    return [Placed::class => 'onPlaced', MoneyBack::class => [['first', 10], ['second']], KernelEvents::REQUEST => 'onRequest', 'app.done' => 'onDone', StoreEvents::SAVED => ['onSaved', 3]];
  }
}
class T implements EventSubscriberInterface { public static function getSubscribedEvents() { return [Placed::class => ['mail', -5]]; } }`,
			[]string{placed + ` > App\S\onPlaced`, back + ` > App\S\first`, back + ` > App\S\second`, placed + ` > App\T\mail`},
		},
		"a method name that is not a plain string": {
			`class S { public static function getSubscribedEvents() { return [Placed::class => self::METHOD, MoneyBack::class => [], Refund::class => [[]]]; } }`,
			nil,
		},
		"attribute on methods": {
			`class L { #[AsEventListener] public function a(Placed $e) {} #[AsEventListener(event: MoneyBack::class, priority: 7)] public function b($e) {} }`,
			[]string{placed + ` > App\L\a`, back + ` > App\L\b`},
		},
		"attribute on the class": {
			`#[AsEventListener(event: Placed::class, method: 'run')]
#[AsEventListener(MoneyBack::class)]
#[AsEventListener(event: Placed::class)]
class L { public function run() {} public function onRefunded() {} public function __invoke() {} }
#[AsEventListener] class M { public function __invoke(Placed $e) {} }`,
			[]string{placed + ` > App\L\run`, back + ` > App\L\__invoke`, placed + ` > App\L\__invoke`, placed + ` > App\M\__invoke`},
		},
		"events with a name, not a class": {
			`class L { #[AsEventListener(event: 'kernel.response')] public function a(Placed $e) {} #[AsEventListener(event: StoreEvents::SAVED)] public function b(Placed $e) {} }`,
			nil,
		},
	} {
		t.Run(name, func(t *testing.T) { wantLinks(t, symfonyUses+tc.src, tc.want...) })
	}
}

func TestSymfonyDispatch(t *testing.T) {
	const placed, back = ` > symfony-dispatch:App\Event\Placed`, ` > symfony-dispatch:App\Event\Refunded`
	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"literal":                      {`$this->bus->dispatch(new Placed(1));`, []string{`App\C\run` + placed}},
		"through a local":              {`$event = new Placed(); $event->x = 1; $this->d->dispatch($event);`, []string{`App\C\run` + placed}},
		"local reused":                 {`$e = new Placed(); $d->dispatch($e); $e = new MoneyBack(); $d->dispatch($e);`, []string{`App\C\run` + placed, `App\C\run` + back}},
		"local overwritten":            {`$e = new Placed(); $e = $this->next(); $d->dispatch($e);`, nil},
		"parameter is not followed":    {`$d->dispatch($given);`, nil},
		"message with stamps":          {`$this->bus->dispatch(new Placed(), [new DelayStamp(5)]);`, []string{`App\C\run` + placed}},
		"named by its own class":       {`$d->dispatch(new Placed(), Placed::class);`, []string{`App\C\run` + placed}},
		"named by another class":       {`$d->dispatch(new Placed(), MoneyBack::class);`, []string{`App\C\run` + back}},
		"named by a constant":          {`$d->dispatch(new Placed(), StoreEvents::SAVED);`, nil},
		"named by a string":            {`$d->dispatch(new Placed(), 'app.done');`, nil},
		"anonymous class":              {`$d->dispatch(new class {});`, nil},
		"nothing sent, or not a class": {`$d->dispatch(); $d->dispatch(5); $d->dispatch($a->b());`, nil},
		"another method":               {`$d->send(new Placed());`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			wantLinks(t, symfonyUses+`class C { public function run(Placed $given) { `+tc.body+` } }`, tc.want...)
		})
	}
}

// A local of one method says nothing about the same name in the next.
func TestSymfonyLocalsStayInTheirMethod(t *testing.T) {
	wantLinks(t, symfonyUses+`class C { function a() { $e = new Placed(); } function b($e, $d) { $d->dispatch($e); } }
function f() { $e = new Placed(); } function g($e, $d) { $d->dispatch($e); }`)
}

// Two listeners of one event in one file share its symbol.
func TestSymfonySymbolIsEmittedOncePerFile(t *testing.T) {
	em := mustRun(t, symfonyUses+`class L { #[AsEventListener] function a(Placed $e) {} #[AsEventListener] function b(Placed $e) {} }`)
	n := 0
	for _, s := range em.symbols {
		if s.Qualified == `symfony-dispatch:App\Event\Placed` {
			n++
			if s.Name != "Placed" || s.Kind != model.KindConstant {
				t.Errorf("symbol = %+v", s)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d symbols, want 1", n)
	}
}

func TestSymfonyEmitterErrorsPropagate(t *testing.T) {
	for name, src := range map[string]string{
		"handler":    `#[AsMessageHandler] class H { function __invoke(Ship $m) {} }`,
		"method":     `class H { #[AsMessageHandler] function m(Ship $m) {} }`,
		"subscriber": `class S { static function getSubscribedEvents() { return [Placed::class => 'm']; } function m() {} }`,
		"dispatch":   `class C { function m($d) { $d->dispatch(new Placed()); } }`,
	} {
		t.Run(name, func(t *testing.T) {
			clean := mustRun(t, symfonyUses+src)
			for i := 1; i <= clean.nEdge; i++ {
				if err := run(t, symfonyUses+src, &rec{failEdgeAt: i}); err == nil {
					t.Errorf("edge %d: error swallowed", i)
				}
			}
			for i := 1; i <= clean.nSym; i++ {
				if err := run(t, symfonyUses+src, &rec{failSymbolAt: i}); err == nil {
					t.Errorf("symbol %d: error swallowed", i)
				}
			}
		})
	}
}

// A class still being typed may have no body to read methods from.
func TestSymfonyClassWithoutABodyHasNoMethods(t *testing.T) {
	if got := (&walker{}).methodNodes(nil); got != nil {
		t.Errorf("methods %v, want none", got)
	}
	wantLinks(t, symfonyUses+`#[AsMessageHandler] class H`)
}
