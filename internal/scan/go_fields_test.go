package scan_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A handler reaches storage through its fields. Two packages declare a Service
// and another type has a method of the same name.
var goShop = map[string]string{
	"go.mod": "module example.com/shop\n\ngo 1.22\n",
	"handler/order.go": `package handler

import (
	"database/sql"

	"example.com/shop/orders"
)

type base struct{ audit *orders.Log }

type OrderHandler struct {
	base
	s, backup orders.Service
	db        *sql.DB
	hook      func()
	deps      struct{ x int }
}

func (h *OrderHandler) Create()  { h.s.Save(1) }
func (h *OrderHandler) Restore() { h.backup.Save(1) }
func (h *OrderHandler) Audit()   { h.audit.Write() }
func (h *OrderHandler) Explicit() { h.base.audit.Write() }
func (h *OrderHandler) Raw()     { h.db.Exec("x") }
func (h *OrderHandler) Hooked()  { h.hook() }
`,
	"handler/deep.go":   "package handler\n\ntype App struct{ orders *OrderHandler }\n\nfunc (a *App) Run() { a.orders.s.Save(2) }\n\nfunc Boot(a *App) { a.orders.Create() }\n",
	"orders/service.go": "package orders\n\ntype Saver interface{ Save(n int) }\n\ntype Service interface{ Saver }\n\ntype Log struct{}\n\nfunc (l *Log) Write() {}\n",
	"orders/store.go":   "package orders\n\ntype Store struct{ rows Rows }\n\ntype Rows = Table\n\ntype Table struct{}\n\nfunc (t *Table) Insert() {}\n\nfunc (s *Store) Save(n int) { s.rows.Insert() }\n",
	"other/service.go":  "package other\n\ntype Service struct{}\n\nfunc (s *Service) Save(n int) {}\n\nfunc (s *Service) Write() {}\n\nfunc (s *Service) Exec(q string) {}\n\nfunc (s *Service) hook() {}\n\nfunc (s *Service) Insert() {}\n",
}

func TestGoCallsBindThroughFields(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, goShop)
	mustScan(t, root)
	for source, want := range map[string][]string{
		"handler.OrderHandler.Create":   {"orders.Saver.Save 1.0"},
		"handler.OrderHandler.Restore":  {"orders.Saver.Save 1.0"},
		"handler.OrderHandler.Audit":    {"orders.Log.Write 1.0"},
		"handler.OrderHandler.Explicit": {"orders.Log.Write 1.0"},
		"handler.OrderHandler.Raw":      nil, // database/sql is not in the repo
		"handler.App.Run":               {"orders.Saver.Save 1.0"},
		"handler.Boot":                  {"handler.OrderHandler.Create 1.0"},
		"orders.Store.Save":             {"orders.Table.Insert 1.0"},
	} {
		if got := callsOf(t, root, source); !slices.Equal(got, want) {
			t.Errorf("%s calls %q, want %q", source, got, want)
		}
	}
}

// goScanOf is what a full scan of a copy of root links source to.
func goScanOf(t *testing.T, root, source string) []string {
	t.Helper()
	fresh := t.TempDir()
	for _, dir := range []string{"handler", "orders", "other"} {
		if err := os.CopyFS(filepath.Join(fresh, dir), os.DirFS(filepath.Join(root, dir))); err != nil {
			t.Fatal(err)
		}
	}
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	writeTree(t, fresh, map[string]string{"go.mod": string(mod)})
	mustScan(t, fresh)
	return callsOf(t, fresh, source)
}

// Every step edits files other than the caller's. Its links must follow as a
// full scan would have them.
func TestGoFieldLinksFollowEditsElsewhere(t *testing.T) {
	t.Parallel()
	const app = "package handler\n\ntype App struct{ orders *OrderHandler }\n\nfunc (a *App) Run() { a.orders.s.Save(2) }\n\nfunc Boot(a *App) { a.orders.Create() }\n"
	handler := func(fields string) string {
		return "package handler\n\nimport (\n\t\"example.com/shop/orders\"\n\t\"example.com/shop/other\"\n)\n\nvar _ other.Service\nvar _ orders.Store\n\ntype OrderHandler struct {\n" + fields + "\n}\n"
	}
	root := t.TempDir()
	writeTree(t, root, goShop)
	mustScan(t, root)
	for _, step := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"another type", map[string]string{"handler/order.go": handler("\ts *other.Service")}, "other.Service.Save 1.0"},
		{"another name", map[string]string{"handler/order.go": handler("\tt *other.Service")}, ""},
		{"the name back", map[string]string{"handler/order.go": handler("\ts orders.Service")}, "orders.Saver.Save 1.0"},
		{"through an embedded struct", map[string]string{"handler/order.go": handler("\tcore") + "\ntype core struct{ s *orders.Store }\n"}, "orders.Store.Save 1.0"},
		{"the embedded struct loses it", map[string]string{"handler/order.go": handler("\tcore") + "\ntype core struct{}\n"}, ""},
		{"an alias", map[string]string{"handler/order.go": handler("\ts orders.Alias"), "orders/alias.go": "package orders\n\ntype Alias = Store\n"}, "orders.Store.Save 1.0"},
		{"the alias moves", map[string]string{"orders/alias.go": "package orders\n\nimport \"example.com/shop/other\"\n\ntype Alias = other.Service\n"}, "other.Service.Save 1.0"},
		{"an alias of a type without it", map[string]string{
			"orders/alias.go":  "package orders\n\ntype Alias = Thin\n",
			"orders/thin.go":   "package orders\n\ntype Thin struct{}\n",
			"orders/parent.go": "package orders\n\ntype Parent struct{}\n\nfunc (p *Parent) Save(n int) {}\n",
		}, ""},
		{"the aliased type embeds one that has it", map[string]string{"orders/thin.go": "package orders\n\ntype Thin struct{ Parent }\n"}, "orders.Parent.Save 1.0"},
		{"back to the other alias", map[string]string{"orders/alias.go": "package orders\n\nimport \"example.com/shop/other\"\n\ntype Alias = other.Service\n"}, "other.Service.Save 1.0"},
		{"the caller only", map[string]string{"handler/deep.go": "package handler\n\ntype App struct{ orders *OrderHandler }\n\nfunc (a *App) Run() { x := 1; a.orders.s.Save(x) }\n"}, "other.Service.Save 1.0"},
		{"the caller back", map[string]string{"handler/deep.go": app}, "other.Service.Save 1.0"},
	} {
		writeTree(t, root, step.files)
		mustScan(t, root)
		got := callsOf(t, root, "handler.App.Run")
		if want := goScanOf(t, root, "handler.App.Run"); !slices.Equal(got, want) {
			t.Errorf("%s: update gives %q, a full scan %q", step.name, got, want)
		}
		if step.want != "" && !slices.Equal(got, []string{step.want}) {
			t.Errorf("%s: calls %q, want %s", step.name, got, step.want)
		}
	}
	if err := os.Remove(filepath.Join(root, "handler/order.go")); err != nil {
		t.Fatal(err)
	}
	mustScan(t, root)
	if got, want := callsOf(t, root, "handler.App.Run"), goScanOf(t, root, "handler.App.Run"); !slices.Equal(got, want) {
		t.Errorf("file gone: update gives %q, a full scan %q", got, want)
	}
}

// Two fields of one type share a link in the index, and the second name must
// survive a scan that reads only the caller.
func TestGoFieldsOfOneTypeAreBothKnownWhenOnlyTheCallerChanges(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, goShop)
	writeTree(t, root, map[string]string{"handler/use.go": "package handler\n\nfunc Use(h *OrderHandler) {}\n"})
	mustScan(t, root)
	writeTree(t, root, map[string]string{"handler/use.go": "package handler\n\nfunc Use(h *OrderHandler) { h.backup.Save(1) }\n"})
	mustScan(t, root)
	if got := callsOf(t, root, "handler.Use"); !slices.Equal(got, []string{"orders.Saver.Save 1.0"}) {
		t.Errorf("got %q", got)
	}
}

// Per-platform files declare one struct twice. A field they disagree on has no
// type the scan can know, so a call through it stays a guess.
func TestGoFieldDeclaredTwiceWithTwoTypesIsAGuess(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"go.mod":    "module example.com/m\n",
		"p/a.go":    "package p\n\ntype A struct{}\n\nfunc (a *A) Go() {}\n\ntype B struct{}\n\nfunc (b *B) Go() {}\n",
		"p/lin.go":  "//go:build linux\n\npackage p\n\ntype Host struct {\n\tsame *A\n\teither *A\n}\n",
		"p/mac.go":  "//go:build darwin\n\npackage p\n\ntype Host struct {\n\tsame *A\n\teither *B\n}\n",
		"p/call.go": "package p\n\nfunc Same(h *Host) { h.same.Go() }\n\nfunc Either(h *Host) { h.either.Go() }\n",
	})
	mustScan(t, root)
	if got := callsOf(t, root, "p.Same"); !slices.Equal(got, []string{"p.A.Go 1.0"}) {
		t.Errorf("the field both agree on: %q", got)
	}
	for _, link := range callsOf(t, root, "p.Either") {
		if link[len(link)-3:] != "0.3" {
			t.Errorf("the field they disagree on gave %q", link)
		}
	}
}
