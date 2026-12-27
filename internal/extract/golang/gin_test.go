package golang

import (
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

type kindEmitter struct{ edges []string }

func (e *kindEmitter) Symbol(extract.EmittedSymbol) error { return nil }
func (e *kindEmitter) Edge(edge extract.EmittedEdge) error {
	if edge.Kind == model.EdgeCalls || edge.Kind == model.EdgeReferences {
		e.edges = append(e.edges, string(edge.Kind)+" "+edge.TargetQualified)
	}
	return nil
}

func TestGinHandlersAreCalledByWhatRegistersThem(t *testing.T) {
	const gin = `"github.com/gin-gonic/gin"`
	for name, c := range map[string]struct {
		imports, body string
		want          []string
	}{
		"a route":              {gin, `r.POST("/x", mw, h.Create)`, []string{"calls p.R.POST", "calls p.mw", "calls h.Create"}},
		"the path is no call":  {gin, `r.GET(path, show)`, []string{"calls p.R.GET", "references p.path", "calls p.show"}},
		"method and path":      {gin, `r.Handle(verb, path, show)`, []string{"calls p.R.Handle", "references p.verb", "references p.path", "calls p.show"}},
		"middleware":           {gin, `r.Use(mw)`, []string{"calls p.R.Use", "calls p.mw"}},
		"a middleware factory": {gin, `r.Use(auth())`, []string{"calls p.R.Use", "calls p.auth"}},
		"a renamed import":     {"g " + gin, `r.GET("/x", show)`, []string{"calls p.R.GET", "calls p.show"}},
		"kept elsewhere first": {gin, `keep(show); r.GET("/x", show)`, []string{"calls p.keep", "calls p.R.GET", "references p.show", "calls p.show"}},
		"no route":             {gin, `r.Do("/x", show); GET("/x", show)`, []string{"calls p.R.Do", "calls p.GET", "references p.show"}},
		"stored on the way":    {gin, `r.GET("/x", T{show})`, []string{"calls p.R.GET", "references p.show"}},
		"another router":       {`"github.com/labstack/echo"`, `r.GET("/x", show)`, []string{"calls p.R.GET", "references p.show"}},
	} {
		src := "package p\n\nimport " + c.imports + "\n\nfunc routes(r *R, h *H) { " + c.body + " }\n"
		e := &kindEmitter{}
		if err := extractSource(t, src, e); err != nil {
			t.Fatal(err)
		}
		for i := range e.edges { // bare calls are qualified by the resolver
			for _, bare := range []string{"auth", "keep", "GET"} {
				if e.edges[i] == "calls "+bare {
					e.edges[i] = "calls p." + bare
				}
			}
		}
		slices.Sort(e.edges)
		slices.Sort(c.want)
		if !slices.Equal(e.edges, c.want) {
			t.Errorf("%s:\n got %q\nwant %q", name, e.edges, c.want)
		}
	}
}
