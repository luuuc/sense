package scan_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/scan"
)

// Functions and methods passed, stored and returned rather than called. Several
// names here also exist where they do not belong.
var goValues = map[string]string{
	"go.mod": "module example.com/app\n",
	"web/routes.go": `package web

import (
	"strings"

	"example.com/app/auth"
)

type Server struct {
	h    *Handler
	name string
}

type base struct{}

func (b *base) Health() {}

type Handler struct {
	base
	Label string
}

func (h *Handler) Create() {}
func (h *Handler) Delete() {}

func use(args ...any) {}
func plain()          {}
func stored()         {}
func returned()       {}
func keyed()          {}
func sent()           {}
func listed()         {}
func initial()        {}
func twice()          {}

const limit = 3

var table = map[string]func(){"a": initial}

func (s *Server) Routes(h *Handler, local func(), ch chan func()) func() {
	use(plain, h.Create, s.h.Delete, h.Health, auth.Check, strings.ToUpper)
	use(local, h.Label, s.name, s.h.Label, limit, nil, auth.Limit, missing, h.Missing)
	run := stored
	use(map[string]func(){"keyed": keyed}, []func(){listed})
	ch <- sent
	twice()
	use(twice, run)
	return returned
}

func Expr() { use((*Handler).Create, Handler.Delete) }
`,
	"auth/auth.go": "package auth\n\nconst Limit = 2\n\nfunc Check() {}\n",
	// The same names elsewhere: nothing above may bind here.
	"other/other.go": "package other\n\nfunc missing() {}\n\nfunc Label() {}\n\nfunc name() {}\n\nfunc local() {}\n\nfunc ToUpper() {}\n\nfunc Missing() {}\n",
}

func referencesOf(t *testing.T, root, source string) []string {
	t.Helper()
	rows, err := openSnapshotDB(t, root).Query(`
		SELECT d.qualified || ' ' || e.confidence FROM sense_edges e
		JOIN sense_symbols s ON s.id = e.source_id
		JOIN sense_symbols d ON d.id = e.target_id
		WHERE e.kind = 'references' AND s.qualified = ? ORDER BY 1`, source)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestGoFunctionsUsedAsValuesAreReferenced(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, goValues)
	res, err := scan.Run(context.Background(), quietOpts(root))
	if err != nil {
		t.Fatal(err)
	}
	// A value that is no function is not a link the scan failed to make.
	if res.Unresolved != 0 {
		t.Errorf("%d unresolved, want 0", res.Unresolved)
	}
	for source, want := range map[string][]string{
		"web.Server.Routes": {
			"auth.Check 1.0", "web.Handler.Create 1.0", "web.Handler.Delete 1.0", "web.base.Health 1.0",
			"web.keyed 1.0", "web.limit 1.0", "web.listed 1.0", "web.plain 1.0", "web.returned 1.0",
			"web.sent 1.0", "web.stored 1.0", // twice is called too
		},
		"web.table": {"web.initial 1.0"},
		"web.Expr":  {"web.Handler.Create 1.0", "web.Handler.Delete 1.0"},
	} {
		if got := referencesOf(t, root, source); !slices.Equal(got, want) {
			t.Errorf("%s references\n got %q\nwant %q", source, got, want)
		}
	}
	for _, link := range callsOf(t, root, "web.Server.Routes") {
		if strings.HasPrefix(link, "web.Handler") || strings.HasPrefix(link, "web.plain") {
			t.Errorf("a function passed on is not called: %s", link)
		}
	}
}

// The function may be written after the file that passes it.
func TestGoFunctionValuesFollowEditsElsewhere(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"go.mod":   "module example.com/app\n",
		"p/use.go": "package p\n\nfunc Use(h *H) { take(run, h.svc.Go) }\n\nfunc take(args ...any) {}\n\ntype H struct{ svc *S }\n",
		"p/s.go":   "package p\n\ntype S struct{}\n",
		"q/q.go":   "package q\n\nfunc run() {}\n\nfunc Go() {}\n",
	})
	mustScan(t, root)
	if got := referencesOf(t, root, "p.Use"); len(got) != 0 {
		t.Errorf("nothing to reference yet: %q", got)
	}
	writeTree(t, root, map[string]string{"p/s.go": "package p\n\ntype S struct{}\n\nfunc (s *S) Go() {}\n\nfunc run() {}\n"})
	mustScan(t, root)
	if got, want := referencesOf(t, root, "p.Use"), []string{"p.S.Go 1.0", "p.run 1.0"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
