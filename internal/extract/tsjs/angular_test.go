package tsjs

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const fromAngular = "import { Component, inject } from '@angular/core';\n"

// ngFrom lists what a symbol reaches: "calls Pay.charge".
func ngFrom(r *recorder, source string) []string {
	var out []string
	for _, e := range r.edges {
		if e.SourceQualified == source {
			out = append(out, fmt.Sprintf("%s %s", e.Kind, e.TargetQualified))
		}
	}
	slices.Sort(out)
	return out
}

func selectors(r *recorder) []string {
	var out []string
	for _, s := range r.symbols {
		if strings.HasPrefix(s.Qualified, "ng-selector:") {
			out = append(out, s.Qualified+" of "+s.Receiver)
		}
	}
	return out
}

func wantFrom(t *testing.T, r *recorder, source string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := ngFrom(r, source); !slices.Equal(got, want) {
		t.Errorf("%s reaches %q, want %q", source, got, want)
	}
}

func TestInjectTypesItsField(t *testing.T) {
	body := `
export class Cart {
	private readonly pay = inject(PayService);
	private maybe = inject<PayService>(PayService, { optional: true });
	private token = inject(PAY_TOKEN);
	private made = inject(makeIt());
	charge() { this.pay.charge(); const log = inject(LogService); log.add(); this.token.use(); }
}`
	r := parseTS(t, fromAngular+body, "cart.ts")
	wantFrom(t, r, "Cart", "composes PayService", "composes PayService", "calls inject", "calls inject", "calls makeIt")
	wantFrom(t, r, "Cart.charge", "calls PayService.charge", "calls LogService.add", "calls inject", "calls token.use", "references Cart.token")

	r = parseTS(t, "import { inject } from 'mobx-react';\n"+body, "cart.ts")
	if e := findEdg(r, "Cart", "PayService", "composes"); e != nil {
		t.Errorf("another library's inject typed a field: %+v", e)
	}
}

// A field that computes its value is a member with calls of its own.
func TestFieldThatComputesIsAMember(t *testing.T) {
	r := parseTS(t, fromAngular+`
export class Cart {
	private pay = inject(PayService);
	readonly allowed$ = this.pay.allowed$.pipe(switchMap((id) => this.check(id)));
	readonly total = computed(() => this.allowed$ + 1);
	readonly later = (dialog: DialogService) => dialog.open(CartDialog, CART_DATA);
	readonly user$ = inject(Accounts).user$(1);
	readonly pick = function () { load(); };
	readonly size = input(Size.Big);
	name = 'cart';
	plain;
}`, "cart.ts")
	wantFrom(t, r, "Cart", "composes PayService",
		"calls Cart.allowed$", "calls Cart.total", "calls Cart.later", "calls Cart.user$", "calls Cart.pick", "calls input")
	wantFrom(t, r, "Cart.allowed$", "calls switchMap", "calls Cart.check", "references PayService.allowed$")
	wantFrom(t, r, "Cart.total", "calls computed", "references Cart.allowed$")
	wantFrom(t, r, "Cart.later", "calls DialogService.open", "references CartDialog")
	wantFrom(t, r, "Cart.pick", "calls load")
}

func TestClassCallsWhatAngularRuns(t *testing.T) {
	r := parseTS(t, fromAngular+`
@Directive({ selector: '[appFocus]' })
export class Focus {
	constructor() {}
	ngOnInit() {}
	@HostListener('window:resize') resize() {}
	@Input() set size(s: string) {}
	other() {}
}`, "focus.ts")
	wantFrom(t, r, "Focus", "calls Focus.constructor", "calls Focus.ngOnInit", "calls Focus.resize")
}

func TestComponentReachesItsTemplateAndImports(t *testing.T) {
	const class = "\n})\nexport class Cart { total() {} }"
	for options, want := range map[string][]string{
		`templateUrl: './cart.component.html'`:                                 {"calls ng-template:src/shop/cart.component.html"},
		`templateUrl: '../base.component.html'`:                                {"calls ng-template:src/base.component.html"},
		`templateUrl: './cart.html'`:                                           nil,
		`templateUrl: file`:                                                    nil,
		"template: `<app-row (picked)=\"total()\"/>\n{{ total }}`":             {"calls Cart.total", "calls ng-selector:app-row"},
		`imports: [Row, SharedModule, ROWS, ...more], hostDirectives: [Focus]`: {"calls Row", "calls Focus"},
		`imports: rows, standalone, ...rest`:                                   nil,
		`selector: 'app-cart, app-cart[big], [appCart], b'`:                    nil,
	} {
		r := parseTS(t, fromAngular+"@Component({ "+options+class, "src/shop/cart.component.ts")
		wantFrom(t, r, "Cart", want...)
		if got := selectors(r); strings.HasPrefix(options, "selector") != slices.Equal(got, []string{"ng-selector:app-cart of Cart"}) {
			t.Errorf("%s: selectors = %q", options, got)
		}
	}
	for _, src := range []string{"@Component()\nexport class Cart {}", "@Component(options)\nexport class Cart {}", "@Injectable({ selector: 'app-cart' })\nexport class Cart {}"} {
		if r := parseTS(t, fromAngular+src, "cart.ts"); len(r.edges) > 0 {
			t.Errorf("%s emits %+v", src, r.edges)
		}
	}
}

// Tests and stories declare a stand-in with the selector of the real component.
func TestSelectorOfAStandInIsLeftOut(t *testing.T) {
	for _, file := range []string{"cart.component.spec.ts", "cart.component.stories.ts"} {
		r := parseTS(t, fromAngular+"@Component({ selector: 'app-row' }) class FakeRow {}", file)
		if got := selectors(r); got != nil {
			t.Errorf("%s: selectors = %q", file, got)
		}
	}
}

func TestRouteReachesItsComponent(t *testing.T) {
	r := parseTS(t, `import { Routes, RouterModule } from '@angular/router';
export const routes: Routes = [
	{ path: 'cart', component: Cart, children: [{ path: 'row', component: Row }] },
	{ path: 'pay', loadComponent: () => import('./pay').then((m) => m.Pay) },
	{ path: 'all', loadChildren: () => import('./all').then((m) => m.routes) },
	{ path: 'odd', loadComponent: () => load(), component: pick() },
	{ path: 'def', loadComponent: () => import('./def') },
];
@NgModule({ imports: [RouterModule.forChild([{ path: '', component: Home }])] })
export class ShopModule {}
register({ component: Loose });
`, "src/shop.routes.ts")
	wantFrom(t, r, "routes", "calls Cart", "calls Row", "calls Pay", "calls routes")
	wantFrom(t, r, "ShopModule", "calls Home")
	for _, e := range r.edges {
		if e.TargetQualified == "Pay" && (e.TargetImportPath != "./src/pay" || e.TargetInPackage != "Pay") {
			t.Errorf("Pay is looked for in %q as %q", e.TargetImportPath, e.TargetInPackage)
		}
		if e.TargetQualified == "Loose" {
			t.Errorf("a route nothing holds is linked: %+v", e)
		}
	}

	if r := parseTS(t, "export const story = { component: Cart }", "cart.stories.ts"); findEdg(r, "story", "Cart", "calls") != nil {
		t.Error("an object outside Angular is read as a route")
	}
}

func TestAbstractMethodsAreMembers(t *testing.T) {
	r := parseTS(t, `
export abstract class Pay {
	abstract charge(): void;
	abstract allowed$: (id: string) => boolean;
	flag$: <T>(key: T) => T;
	abstract name: string;
	total() {}
}
export class Real { slot: () => void; }`, "pay.ts")
	var got []string
	for _, s := range r.symbols {
		if s.ParentQualified != "" {
			got = append(got, string(s.Kind)+" "+s.Qualified)
		}
	}
	if want := []string{"method Pay.charge", "method Pay.allowed$", "method Pay.flag$", "method Pay.total"}; !slices.Equal(got, want) {
		t.Errorf("members = %q, want %q", got, want)
	}
}

const wholeComponent = fromAngular + `
@Component({ selector: 'app-cart', templateUrl: './cart.component.html', template: '<a [b]="c"/>', imports: [Row] })
export class Cart extends Base {
	private pay = inject(PayService);
	total = computed(() => this.pay.sum(Sum));
	@HostListener('x') on() { this.pay.charge(this.total); }
}
export const routes = [{ component: Cart }, { loadComponent: () => import('./a').then((m) => m.A) }];
`

// A file is read while it is being typed, so it can end anywhere.
func TestAngularFileCutAnywhere(t *testing.T) {
	for i := range wholeComponent {
		parseTS(t, wholeComponent[:i], "cart.component.ts")
	}
}

func TestAngularKeepsAFailure(t *testing.T) {
	whole := parseTS(t, wholeComponent, "test.ts")
	for left := range whole.symbols {
		if parseWithEmitter(t, wholeComponent, &failAfter{symbolsLeft: left, edgesLeft: len(whole.edges)}) == nil {
			t.Errorf("a failure after %d symbols is lost", left)
		}
	}
	for left := range whole.edges {
		if parseWithEmitter(t, wholeComponent, &failAfter{symbolsLeft: len(whole.symbols), edgesLeft: left}) == nil {
			t.Errorf("a failure after %d edges is lost", left)
		}
	}
}
