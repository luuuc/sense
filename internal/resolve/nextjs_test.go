package resolve_test

import (
	"testing"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

func routeRefs(paths ...string) []model.SymbolRef {
	refs := []model.SymbolRef{
		{ID: 1, Qualified: "Page", Kind: model.KindFunction, FileID: 1, Path: "apps/web/ui/page.tsx", Language: "tsx"},
		{ID: 2, Qualified: "Admin", Kind: model.KindFunction, FileID: 2, Path: "apps/admin/ui/page.tsx", Language: "tsx"},
	}
	for i, p := range paths {
		refs = append(refs, model.SymbolRef{ID: int64(10 + i), Qualified: "GET", Kind: model.KindConstant, FileID: int64(10 + i), Path: p, Language: "typescript"})
	}
	return refs
}

// A request binds to the route file whose folders match its path, the closest
// one as Next ranks them, and to nothing when two match alike.
func TestNextRequestBindsToItsRouteFile(t *testing.T) {
	const web = "apps/web/app/"
	for name, c := range map[string]struct {
		routes []string
		target string
		source int64
		want   int64 // 0 binds nothing
	}{
		"named folders":                {[]string{web + "api/links/route.ts", web + "api/links/count/route.ts"}, "GET /api/links/count", 1, 11},
		"a parameter":                  {[]string{web + "api/links/[id]/route.ts", web + "api/links/route.ts"}, "GET /api/links/*", 1, 10},
		"a name before a parameter":    {[]string{web + "api/links/[id]/route.ts", web + "api/links/count/route.ts"}, "GET /api/links/count", 1, 11},
		"a value never takes a name":   {[]string{web + "api/links/count/route.ts"}, "GET /api/links/*", 1, 0},
		"groups and slots do not show": {[]string{web + "(ee)/api/@modal/events/route.tsx"}, "GET /api/events", 1, 10},
		"a catch-all takes the rest":   {[]string{web + "api/auth/[...all]/route.js"}, "GET /api/auth/a/b", 1, 10},
		"a catch-all takes at least 1": {[]string{web + "api/auth/[...all]/route.js"}, "GET /api/auth", 1, 0},
		"an optional one takes none":   {[]string{web + "api/auth/[[...all]]/route.js"}, "GET /api/auth", 1, 10},
		"a parameter before catch-all": {[]string{web + "api/[...all]/route.ts", web + "api/[id]/route.ts"}, "GET /api/x", 1, 11},
		"two that match alike":         {[]string{web + "(a)/api/x/route.ts", web + "(b)/api/x/route.ts"}, "GET /api/x", 1, 0},
		"its own app, web":             {[]string{web + "api/x/route.ts", "apps/admin/app/api/x/route.ts"}, "GET /api/x", 1, 10},
		"its own app, admin":           {[]string{web + "api/x/route.ts", "apps/admin/app/api/x/route.ts"}, "GET /api/x", 2, 11},
		"a folder named app above":     {[]string{"app/src/app/api/x/route.ts"}, "GET /api/x", 1, 10},
		"a longer path":                {[]string{web + "api/x/y/route.ts"}, "GET /api/x", 1, 0},
		"a shorter path":               {[]string{web + "api/x/route.ts"}, "GET /api/x/y", 1, 0},
		"another method":               {[]string{web + "api/x/route.ts"}, "POST /api/x", 1, 0},
		"not a route file":             {[]string{web + "api/x/router.ts", web + "api/x/route.test.ts", "lib/api/x/route.ts"}, "GET /api/x", 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r, ok := resolve.NewIndex(routeRefs(c.routes...)).Resolve(resolve.Request{
				Target: "next-route:" + c.target, Kind: model.EdgeCalls, SourceFileID: c.source, BaseConfidence: 0.9,
			})
			if ok != (c.want != 0) || r.SymbolID != c.want {
				t.Fatalf("bound to %d (%v), want %d", r.SymbolID, ok, c.want)
			}
			if ok && r.Confidence != 0.9 {
				t.Errorf("confidence %v, want the edge's own", r.Confidence)
			}
		})
	}
}

// A const imported by name binds in the file it comes from, unless that file
// only passes it on.
func TestImportedConstBindsInItsFile(t *testing.T) {
	refs := []model.SymbolRef{
		{ID: 1, Qualified: "Page", Kind: model.KindFunction, FileID: 1, Path: "ui/page.tsx", Language: "tsx"},
		{ID: 2, Qualified: "save", Kind: model.KindConstant, FileID: 2, Path: "lib/other.ts", Language: "typescript"},
		{ID: 3, Qualified: "save", Kind: model.KindConstant, FileID: 3, Path: "lib/actions.ts", Language: "typescript"},
		{ID: 4, Qualified: "save", Kind: model.KindConstant, FileID: 4, Path: "lib/index.ts", Language: "typescript"},
	}
	ix := resolve.NewIndex(refs).WithTSReexports([]resolve.TSReexport{{FileID: 4, Name: "save", Original: "save", Module: "./lib/actions"}})
	for _, module := range []string{"./lib/actions", "./lib/index"} {
		r, ok := ix.Resolve(resolve.Request{
			Target: "save", Kind: model.EdgeCalls, SourceFileID: 1, BaseConfidence: 1, TargetImportPath: module, TargetInPackage: "save",
		})
		if !ok || r.SymbolID != 3 {
			t.Errorf("import from %s bound to %d (%v), want 3", module, r.SymbolID, ok)
		}
	}
}
