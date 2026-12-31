package elixir

import (
	"errors"
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/extract"
)

func template(t *testing.T, file, src string) *recorder {
	t.Helper()
	r := &recorder{}
	if err := (TemplateExtractor{}).Extract(nil, []byte(src), file, r); err != nil {
		t.Fatal(err)
	}
	return r
}

const showTemplate = "phoenix-template:lib/shop_web/templates/order/show.html"

func TestATemplateFileIsASymbolThatCalls(t *testing.T) {
	r := template(t, "lib/shop_web/templates/order/show.html.heex", `<h1 class={title_class(@order)}>
  <%= if open?(@order) do %>
    <.badge kind="open" />
    <ShopWeb.Icons.small />
    <Icons.large />
  <% end %>
  <%# hidden(@order) %>
  <%% quoted(@order) %>
  <%| piped(@order) %>
  <%/ slashed(@order) %>
  <% %>
  <%%>
  {OrderView.render("_line.html", line: 1)}
  <script>var a = {call(1)};</script>
  <style>p {color(red)}</style>
  <p style="x">{after_style(1)}</p>
  <div { unclosed(1)
  <%> never_closed(1)
`)
	equal(t, r.symbols, "function "+showTemplate)
	if got := r.spans[showTemplate]; got != [2]int{1, 19} {
		t.Errorf("the template spans %v", got)
	}
	equal(t, r.from(showTemplate),
		"calls title_class", "calls if", "calls open?", "calls badge", "calls ShopWeb.Icons.small", "calls Icons.large",
		"calls piped", "calls slashed",
		"calls OrderView.render", "calls phoenix-template:OrderView/_line.html", "calls after_style")
	for edge, line := range map[string]int{"title_class": 1, "open?": 2, "badge": 3, "Icons.large": 5, "OrderView.render": 13, "after_style": 16} {
		if got := r.lines["calls "+showTemplate+"->"+edge]; got != line {
			t.Errorf("%s is on line %d, want %d", edge, got, line)
		}
	}
	if r.seen != 12 { // a template hands over no file facts
		t.Errorf("%d emissions", r.seen)
	}
}

// An .eex file has no `{...}` and no component tags.
func TestAnEexFileOnlyHasItsTags(t *testing.T) {
	r := template(t, "lib/shop_web/templates/order/show.html.eex",
		"<p>{not_code(1)}</p>\n<.badge />\n<%= total(@order) %>\n<%= render \"_line.html\" %>\n<%= open(")
	equal(t, r.from(showTemplate), "calls total", "calls render", "calls phoenix-template:/_line.html")
}

func TestTheTemplateExtractorSaysWhatItReads(t *testing.T) {
	e := TemplateExtractor{}
	if e.Grammar() != nil || e.Language() != "eex" || e.Tier() != extract.TierStandard ||
		!slices.Equal(e.Extensions(), []string{".eex", ".heex", ".leex"}) {
		t.Errorf("got %s %v %s", e.Language(), e.Extensions(), e.Tier())
	}
	if err := e.ExtractRaw([]byte("<%= a() %>"), "a.html.eex", &recorder{failAt: 2}); !errors.Is(err, errEmit) {
		t.Errorf("got %v", err)
	}
}
