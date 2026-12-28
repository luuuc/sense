package markup

import (
	"slices"
	"strings"
	"testing"
)

func names(tags []Tag) []string {
	var out []string
	for _, t := range tags {
		out = append(out, t.Name)
	}
	return out
}

func texts(src string, spans []Span) []string {
	var out []string
	for _, s := range spans {
		out = append(out, s.Text([]byte(src)))
	}
	return out
}

func TestScanFindsScriptsTagsAndText(t *testing.T) {
	src := "<script lang=\"ts\">\nif (a < b) {}\n</script>\n<Card a='x>y' b=1 disabled/>hi<br><!-- <Gone/> --></Card>\n<style>p { } <Gone/></style><!doctype html>end"
	doc := Scan([]byte(src), false)
	if len(doc.Scripts) != 1 || doc.Scripts[0].Body.Text([]byte(src)) != "\nif (a < b) {}\n" {
		t.Errorf("scripts = %+v", doc.Scripts)
	}
	if got := names(doc.Tags); !slices.Equal(got, []string{"Card", "br"}) {
		t.Errorf("tags = %q", got)
	}
	var attrs []string
	for _, a := range doc.Tags[0].Attrs {
		attrs = append(attrs, a.Name+"="+a.Value.Text([]byte(src)))
	}
	if !slices.Equal(attrs, []string{"a=x>y", "b=1", "disabled="}) {
		t.Errorf("attributes = %q", attrs)
	}
	if got := texts(src, doc.Styles); !slices.Equal(got, []string{"p { } <Gone/>"}) {
		t.Errorf("styles = %q", got)
	}
	if got := strings.Join(texts(src, doc.Text), "|"); got != "\n|hi|\n|end" {
		t.Errorf("text = %q", got)
	}
}

func TestBracesHideWhatLooksLikeMarkup(t *testing.T) {
	src := "{a < b ? '<Gone/>' : `<Gone ${'}'}/>`}<Card {...rest} {x} on:click={() => { if (a > b) go('}') }} c=\"{d}\" /* }\n>{/* } */ y // }\n}</Card>"
	doc := Scan([]byte(src), true)
	if got := names(doc.Tags); !slices.Equal(got, []string{"Card"}) {
		t.Fatalf("tags = %q", got)
	}
	var values []string
	for _, a := range doc.Tags[0].Attrs {
		values = append(values, a.Value.Text([]byte(src)))
	}
	if want := []string{"{...rest}", "{x}", "{() => { if (a > b) go('}') }}", "{d}", "", "", ""}; !slices.Equal(values[:4], want[:4]) {
		t.Errorf("values = %q", values)
	}
	// Without braces the first `>` ends the tag, as in HTML.
	if doc := Scan([]byte("<a b={c > d}>"), false); len(doc.Text) != 1 {
		t.Errorf("text = %+v", doc.Text)
	}
}

// Whatever is cut off, the scan ends and stays inside the source.
func TestScanSurvivesCutOffFiles(t *testing.T) {
	src := "<script>a</script><Card a={b(\"}\")} c='d' e=f>{x /* y */ `${z}`}<!-- z --></Card><style>q</style>"
	for i := range src {
		for _, braces := range []bool{true, false} {
			for _, s := range Scan([]byte(src[:i]), braces).Text {
				if s.Start < 0 || s.End > i || s.Start >= s.End {
					t.Fatalf("cut at %d: text %+v", i, s)
				}
			}
		}
	}
}

func TestBraced(t *testing.T) {
	src := `a {b} "{c({d: 1})}" {"never closed}`
	if got := texts(src, Braced([]byte(src), Span{0, len(src)})); !slices.Equal(got, []string{"b", "c({d: 1})"}) {
		t.Errorf("braced = %q", got)
	}
	for _, open := range []string{"{", "{'", "{//", "{/*", "{`${", "{`\\"} {
		if got := Closing([]byte(open), 0); got != -1 {
			t.Errorf("Closing(%q) = %d", open, got)
		}
	}
	if got := Closing([]byte(`{a / b + '\'}'}`), 0); got != 14 {
		t.Errorf("Closing = %d", got)
	}
}

// A quote or slashes in a regular expression, or a lone quote, must not hide
// the markup after them.
func TestBracesEndAfterARegexp(t *testing.T) {
	for _, code := range []string{
		`{x.replace(/'/g, "")}`, `{x.replace(/[}"]/, '')}`, `{x.split(/https?:\/\//)}`, `{a / b / c}`, "{x // don't }\n}", `{/'/.test(x)}`, `{/if}`,
	} {
		if got := names(Scan([]byte(code+"<Card />\n<p title='}'>"), true).Tags); !slices.Equal(got, []string{"Card", "p"}) {
			t.Errorf("%s: tags = %q", code, got)
		}
	}
}
