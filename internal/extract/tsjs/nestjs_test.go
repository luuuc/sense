package tsjs

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
)

// Nest applies a guard, interceptor, filter or pipe named in a decorator
// without the decorated code ever calling it. The decorated class or method
// gets the edge, so "who is behind GqlAuthGuard" has an answer.
func TestNestEnhancerDecoratorsLinkTheDecoratedSymbol(t *testing.T) {
	r := parseTS(t, `import { UseGuards, UseInterceptors } from "@nestjs/common";
import { GqlAuthGuard } from "./gql-auth.guard";

@Resolver()
@UseGuards(GqlAuthGuard, RolesGuard)
export class OrdersResolver {
  @Query()
  @UseInterceptors(LoggingInterceptor, new CacheInterceptor())
  @UseFilters(GqlExceptionsFilter)
  list() {}

  @UsePipes(ValidationPipe)
  create() {}

  @Get()
  plain() {}
}

@UseGuards(AdminGuard)
class Internal {}
`, "orders.resolver.ts")

	for _, want := range [][2]string{
		{"OrdersResolver", "GqlAuthGuard"},
		{"OrdersResolver", "RolesGuard"},
		{"OrdersResolver.list", "LoggingInterceptor"},
		{"OrdersResolver.list", "CacheInterceptor"},
		{"OrdersResolver.list", "GqlExceptionsFilter"},
		{"OrdersResolver.create", "ValidationPipe"},
		{"Internal", "AdminGuard"},
	} {
		e := findEdg(r, want[0], want[1], "calls")
		if e == nil {
			t.Errorf("missing calls %s -> %s; edges: %+v", want[0], want[1], r.edges)
			continue
		}
		if e.Confidence != extract.ConfidenceConvention {
			t.Errorf("%s -> %s confidence = %v, want convention", want[0], want[1], e.Confidence)
		}
	}
	if e := findEdg(r, "OrdersResolver", "GqlAuthGuard", "calls"); e != nil && e.TargetImportPath != "./gql-auth.guard" {
		t.Errorf("guard edge import path = %q, want ./gql-auth.guard so the lane binds the imported file", e.TargetImportPath)
	}
	for _, e := range r.edges {
		if e.SourceQualified == "OrdersResolver.plain" {
			t.Errorf("an undecorated method got an enhancer edge: %+v", e)
		}
		if e.SourceQualified == "OrdersResolver.create" && e.TargetQualified == "LoggingInterceptor" {
			t.Errorf("list's decorator leaked to create: %+v", e)
		}
	}
}

// A literal provider swap is the container's wiring: token -> class. The
// token becomes a nest-provider:<token> symbol, and an @Inject(token)
// consumer links to it, so consumer -> token -> class is one chain.
func TestNestProviderSwapsAndTokenInjection(t *testing.T) {
	r := parseTS(t, `@Module({
  providers: [
    I18nService,
    { provide: TRANSLATOR, useExisting: I18nService },
    { provide: APP_INTERCEPTOR, useClass: ContextInterceptor },
    { provide: "MAILER", useClass: SendgridMailer },
    { provide: CLOCK, useFactory: () => new Clock() },
    { provide: CONFIG, useValue: {} },
    { provide: LATER, useClass: forwardRef(() => Later) },
  ],
})
export class AppModule {}

export class OrdersService {
  constructor(
    @Inject(TRANSLATOR) private readonly translator: Translator,
    @Inject("MAILER") mailer: Mailer,
    @Inject() plain: Plain,
  ) {}
}
`, "app.module.ts")

	for _, want := range [][2]string{
		{"nest-provider:TRANSLATOR", "I18nService"},
		{"nest-provider:APP_INTERCEPTOR", "ContextInterceptor"},
		{"nest-provider:MAILER", "SendgridMailer"},
		{"OrdersService", "nest-provider:TRANSLATOR"},
		{"OrdersService", "nest-provider:MAILER"},
	} {
		if findEdg(r, want[0], want[1], "calls") == nil {
			t.Errorf("missing calls %s -> %s; edges: %+v", want[0], want[1], r.edges)
		}
	}
	for _, token := range []string{"TRANSLATOR", "APP_INTERCEPTOR", "MAILER"} {
		if findSym(r, "nest-provider:"+token) == nil {
			t.Errorf("missing synthetic symbol nest-provider:%s", token)
		}
	}
	for _, skipped := range []string{"CLOCK", "CONFIG", "LATER"} {
		if findSym(r, "nest-provider:"+skipped) != nil {
			t.Errorf("nest-provider:%s emitted; only a literal useClass/useExisting class is wiring", skipped)
		}
	}
}

// Only literal wiring counts: a bare or namespaced decorator, a spread
// argument and a computed token emit nothing.
func TestNestWiringIgnoresWhatItCannotRead(t *testing.T) {
	r := parseTS(t, `@Injectable
@common.UseGuards(NsGuard)
@UseGuards(...guards)
export class Svc {
  constructor(@Inject(Tokens.X) x: X, @Optional() y: Y) {}
}
const p = { provide: Tokens.Y, useClass: Impl };
const q = { provide: "", useClass: Impl };
const r = { ...base, provide: Z, useClass: ZImpl };
`, "svc.ts")
	for _, e := range r.edges {
		if e.SourceQualified == "Svc" || e.TargetQualified == "Impl" {
			t.Errorf("unexpected edge from unreadable wiring: %+v", e)
		}
	}
	if findEdg(r, "nest-provider:Z", "ZImpl", "calls") == nil {
		t.Error("a spread beside a literal pair must not hide the pair")
	}
}

// Every emit the wiring makes propagates the emitter's error.
func TestNestWiringPropagatesEmitterErrors(t *testing.T) {
	src := `@UseGuards(G)
class A {
  constructor(@Inject(T) t: X) {}
  @UseGuards(H)
  m() {}
}
const p = { provide: T, useClass: C };
`
	ok := parseWithEmitter(t, src, &failAfter{symbolsLeft: 1000, edgesLeft: 1000})
	if ok != nil {
		t.Fatalf("baseline: %v", ok)
	}
	for edges := 0; edges < 4; edges++ {
		if err := parseWithEmitter(t, src, &failAfter{symbolsLeft: 1000, edgesLeft: edges}); err == nil {
			t.Errorf("edge failure #%d swallowed", edges)
		}
	}
	counter := &failAfter{symbolsLeft: 1000, edgesLeft: 1000}
	_ = parseWithEmitter(t, src, counter)
	syms := 1000 - counter.symbolsLeft // the provider symbol is the last one
	if err := parseWithEmitter(t, src, &failAfter{symbolsLeft: syms - 1, edgesLeft: 1000}); err == nil {
		t.Error("nest-provider symbol failure swallowed")
	}
}
