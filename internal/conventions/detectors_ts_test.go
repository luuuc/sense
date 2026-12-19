package conventions

import (
	"strings"
	"testing"
)

// A TypeScript class holding a service (a constructor parameter property or a
// typed field) depends on it; nothing is mixed in. Nest DI is the common case.
func TestTSHolderWording(t *testing.T) {
	symbols := []symbolRow{
		{id: 1, fileID: 10, name: "AmplicationLogger", qualified: "AmplicationLogger", kind: "class"},
		{id: 2, fileID: 11, name: "OrdersService", kind: "class"},
		{id: 3, fileID: 12, name: "UsersService", kind: "class"},
		{id: 4, fileID: 13, name: "AuthController", kind: "class"},
	}
	files := map[int64]string{10: "libs/logging/logger.ts", 11: "src/orders.service.ts", 12: "src/users.service.ts", 13: "src/auth.controller.ts"}
	edges := []edgeRow{
		{sourceID: 2, targetID: 1, kind: "composes"},
		{sourceID: 3, targetID: 1, kind: "composes"},
		{sourceID: 4, targetID: 1, kind: "composes"},
	}
	convs := detectComposition(symbols, edges, indexSymbols(symbols), files)
	if len(convs) != 1 {
		t.Fatalf("expected one composition row, got %d: %+v", len(convs), convs)
	}
	want := "3 classes depend on AmplicationLogger (constructor-injected or a typed field)"
	if !strings.Contains(convs[0].Description, want) {
		t.Errorf("description = %q, want it to contain %q", convs[0].Description, want)
	}
	if strings.Contains(convs[0].Description, "mix in") {
		t.Errorf("mixin wording over TypeScript holders: %q", convs[0].Description)
	}
}

// Rails lifecycle callbacks are Ruby. A TypeScript class with a method named
// validate (a Passport strategy) is not using one.
func TestRailsCallbacksIgnoreNonRubyFiles(t *testing.T) {
	p := func(id int64) *int64 { return &id }
	var symbols []symbolRow
	files := map[int64]string{}
	for i := int64(1); i <= 5; i++ {
		symbols = append(symbols,
			symbolRow{id: i, fileID: 100 + i, name: "JwtStrategy", kind: "class"},
			symbolRow{id: 10 + i, fileID: 100 + i, name: "validate", kind: "method", parentID: p(i)},
		)
		files[100+i] = "src/auth/jwt.strategy.ts"
	}
	if out := detectRailsCallbacks(symbols, nil, indexSymbols(symbols), files); len(out) != 0 {
		t.Errorf("Rails callback convention over TypeScript: %+v", out)
	}
}

// An intersection type (`type Props = AppRouteProps & {...}`) composes its
// parts: that is mixing in, so the generic wording stays.
func TestTSIntersectionTypesKeepMixinWording(t *testing.T) {
	symbols := []symbolRow{
		{id: 1, fileID: 10, name: "AppRouteProps", qualified: "AppRouteProps", kind: "type"},
		{id: 2, fileID: 11, name: "PropsA", kind: "type"},
		{id: 3, fileID: 12, name: "PropsB", kind: "type"},
		{id: 4, fileID: 13, name: "PropsC", kind: "type"},
	}
	files := map[int64]string{10: "src/routes.ts", 11: "src/a.tsx", 12: "src/b.tsx", 13: "src/c.tsx"}
	edges := []edgeRow{
		{sourceID: 2, targetID: 1, kind: "composes"},
		{sourceID: 3, targetID: 1, kind: "composes"},
		{sourceID: 4, targetID: 1, kind: "composes"},
	}
	convs := detectComposition(symbols, edges, indexSymbols(symbols), files)
	if len(convs) != 1 || !strings.Contains(convs[0].Description, "3 types mix in AppRouteProps") {
		t.Errorf("intersection types must keep the mixin wording, got %+v", convs)
	}
}
