package resolve

import (
	"path"
	"strings"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// nextjs.go binds a request to the Next.js route file that answers it.
// `app/api/links/[id]/route.ts` answers /api/links/<anything>, and its export
// GET answers a GET. The table is read off the symbols the index already has.

// NextRouteMethods are the exports of a route file that answer a request.
var NextRouteMethods = map[string]bool{
	"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true,
}

var nextRouteFiles = map[string]bool{"route.ts": true, "route.tsx": true, "route.js": true, "route.jsx": true}

// nextRoute is one route file's path: the folder that holds `app`, and the
// folders below it that show in an address.
type nextRoute struct {
	root     string
	segments []string
	symbol   model.SymbolRef
}

// IsNextRouteFile reports whether a path is an App Router route file.
func IsNextRouteFile(p string) bool { return len(nextRoutePaths(p)) > 0 }

// nextRoutePaths reads the addresses a route file can answer. A folder named
// `app` may sit above the router's own, so each one is tried as its root.
func nextRoutePaths(p string) []nextRoute {
	dir, file := path.Split(p)
	if !nextRouteFiles[file] {
		return nil
	}
	var out []nextRoute
	folders := strings.Split(strings.Trim(dir, "/"), "/")
	for i, folder := range folders {
		if folder == "app" {
			out = append(out, nextRoute{root: path.Join(folders[:i]...), segments: addressSegments(folders[i+1:])})
		}
	}
	return out
}

// addressSegments drops the folders that do not show in an address: a route
// group `(admin)` and a slot `@modal`.
func addressSegments(folders []string) []string {
	var out []string
	for _, f := range folders {
		if !strings.HasPrefix(f, "@") && (!strings.HasPrefix(f, "(") || !strings.HasSuffix(f, ")")) {
			out = append(out, f)
		}
	}
	return out
}

// addNextRoute adds a route file's export to the route table.
func (ix *Index) addNextRoute(r model.SymbolRef) {
	if !NextRouteMethods[r.Qualified] {
		return
	}
	for _, route := range nextRoutePaths(r.Path) {
		route.symbol = r
		ix.nextRoutes[r.Qualified] = append(ix.nextRoutes[r.Qualified], route)
	}
}

// resolveNextRoute binds a `next-route:GET /api/links/*` target. Where several
// apps answer the same address, the one the source file belongs to wins; two
// routes that match equally well bind nothing.
func (ix *Index) resolveNextRoute(req Request) (r Result, ok, handled bool) {
	request, isRoute := strings.CutPrefix(req.Target, extract.PrefixNextRoute)
	if !isRoute {
		return Result{}, false, false
	}
	method, address, _ := strings.Cut(request, " ")
	segments := strings.Split(strings.Trim(address, "/"), "/")
	var best []nextRoute
	bestRank := ""
	for _, route := range ix.nextRoutes[method] {
		fit, matches := matchRoute(route.segments, segments)
		if !matches {
			continue
		}
		rank := "0" + fit
		if inScope(path.Join(".", route.root), ix.fileDir[req.SourceFileID]) {
			rank = "1" + fit
		}
		if rank > bestRank {
			best, bestRank = nil, rank
		}
		if rank == bestRank {
			best = append(best, route)
		}
	}
	if len(best) != 1 {
		return Result{}, false, true
	}
	return Result{SymbolID: best[0].symbol.ID, Confidence: req.BaseConfidence}, true, true
}

// matchRoute fits an address to a route's folders. The fit is one digit per
// folder, comparable as text, as Next ranks them from the left: a name (2), a
// parameter `[id]` (1), a catch-all `[...path]` (0). A "*" in the address is a
// value not known here, so only a parameter takes it.
func matchRoute(folders, segments []string) (fit string, ok bool) {
	for i, folder := range folders {
		optional := strings.HasPrefix(folder, "[[...")
		if optional || strings.HasPrefix(folder, "[...") {
			return fit + "0", optional || i < len(segments)
		}
		switch {
		case i >= len(segments):
			return "", false
		case strings.HasPrefix(folder, "["):
			fit += "1"
		case folder == segments[i]:
			fit += "2"
		default:
			return "", false
		}
	}
	return fit, len(folders) == len(segments)
}
