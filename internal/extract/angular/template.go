package angular

import (
	"regexp"
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/extract/markup"
)

// Use is one thing a template needs from elsewhere.
type Use struct {
	// Name is a member of the component, or what a selector matches.
	Name string
	// Selector says the name is a tag.
	Selector bool
	// Called says a member is called and not only read.
	Called bool
	// Line counts from the first line of the template, which is 1.
	Line int
}

// ReadTemplate lists what a template uses, each thing once: the components it
// puts on screen, and the members its bindings, events, `{{ }}` and `@if`
// blocks name. Directives and pipes are left out. What a member holds is not
// followed: `cart.total()` names cart.
func ReadTemplate(src []byte) []Use {
	r := reader{src: src, seen: map[string]int{}, declared: map[string]bool{}}
	doc := markup.Scan(src, false)
	for _, tag := range doc.Tags {
		r.tag(tag)
	}
	for _, text := range doc.Text {
		r.interpolations(text)
		r.blocks(text)
	}
	return slices.DeleteFunc(r.uses, func(u Use) bool { return !u.Selector && r.declared[u.Name] })
}

type reader struct {
	src  []byte
	uses []Use
	// seen holds the index of each use, by name.
	seen map[string]int
	// declared are the names the template gives to things of its own.
	declared map[string]bool
}

func (r *reader) add(u Use, at int) {
	if i, ok := r.seen[u.Name]; ok {
		r.uses[i].Called = r.uses[i].Called || u.Called
		return
	}
	r.seen[u.Name] = len(r.uses)
	u.Line = 1 + strings.Count(string(r.src[:at]), "\n")
	r.uses = append(r.uses, u)
}

// tag reads one element: its own name when no HTML element has it, and the
// expressions its attributes hold.
func (r *reader) tag(t markup.Tag) {
	if strings.Contains(t.Name, "-") && !strings.HasPrefix(t.Name, "ng-") {
		r.add(Use{Name: t.Name, Selector: true}, t.At)
	}
	for _, a := range t.Attrs {
		switch {
		case strings.HasPrefix(a.Name, "#"), strings.HasPrefix(a.Name, "let-"):
			_, declared, _ := strings.Cut(a.Name, "-")
			r.declared[strings.TrimPrefix(a.Name, "#")] = true
			r.declared[declared] = true
		case strings.HasPrefix(a.Name, "("), strings.HasPrefix(a.Name, "["), strings.HasPrefix(a.Name, "*"):
			r.expression(a.Value.Text(r.src), a.Value.Start)
		default:
			r.interpolations(a.Value)
		}
	}
}

func (r *reader) interpolations(in markup.Span) {
	for _, m := range reInterpolation.FindAllStringSubmatchIndex(in.Text(r.src), -1) {
		r.expression(in.Text(r.src)[m[2]:m[3]], in.Start+m[2])
	}
}

var (
	reInterpolation = regexp.MustCompile(`(?s)\{\{(.*?)\}\}`)
	reBlock         = regexp.MustCompile(`@(?:if|else if|for|switch|case|defer|placeholder|loading)\s*\(`)
	reLet           = regexp.MustCompile(`@let\s+(\w+)\s*=([^;]*);`)
)

// blocks reads the conditions of the control flow blocks: `@if (open()) {`.
func (r *reader) blocks(in markup.Span) {
	text := in.Text(r.src)
	for _, m := range reBlock.FindAllStringIndex(text, -1) {
		end := closing(text, m[1]-1)
		condition := text[m[1]:end]
		if name, _, ok := strings.Cut(condition, " of "); ok && strings.HasPrefix(text[m[0]:], "@for") {
			r.declared[strings.TrimSpace(name)] = true
		}
		r.expression(condition, in.Start+m[1])
	}
	for _, m := range reLet.FindAllStringSubmatchIndex(text, -1) {
		r.declared[text[m[2]:m[3]]] = true
		r.expression(text[m[4]:m[5]], in.Start+m[4])
	}
}

// closing returns the index of the parenthesis that closes the one at open, or
// the end of the text.
func closing(text string, open int) int {
	depth := 0
	for i := open; i < len(text); i++ {
		switch text[i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return len(text)
}

var (
	reString = regexp.MustCompile(`'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*"`)
	reName   = regexp.MustCompile(`[\p{L}_$][\p{L}\p{N}_$]*`)
	reGiven  = regexp.MustCompile(`\b(?:let|as)\s+([\w$]+)`)
)

// keywords are the words of an expression that name nothing.
var keywords = map[string]bool{
	"this": true, "let": true, "of": true, "as": true, "track": true, "trackBy": true, "else": true, "then": true,
	"true": true, "false": true, "null": true, "undefined": true, "typeof": true, "when": true, "on": true, "in": true,
	"$event": true, "$index": true, "$any": true,
}

// expression reads the names at the start of each chain. The template language
// is close to TypeScript and is not it: `a | date`, `let x of xs; trackBy: id`.
func (r *reader) expression(text string, at int) {
	text = reString.ReplaceAllStringFunc(text, func(s string) string { return strings.Repeat(" ", len(s)) })
	for _, m := range reGiven.FindAllStringSubmatch(text, -1) {
		r.declared[m[1]] = true
	}
	for _, m := range reName.FindAllStringIndex(text, -1) {
		name, before, after := text[m[0]:m[1]], strings.TrimSpace(text[:m[0]]), strings.TrimSpace(text[m[1]:])
		if keywords[name] || isPart(before, after) {
			continue
		}
		r.add(Use{Name: name, Called: strings.HasPrefix(after, "(")}, at+m[0])
	}
}

// isPart reports whether what stands around a name makes it something else than
// a member: `x.name`, a pipe, the key of an object, or a digit's suffix.
func isPart(before, after string) bool {
	switch {
	case strings.HasSuffix(before, "this."), strings.HasSuffix(before, "..."):
		return false
	case strings.HasSuffix(before, "."), strings.HasSuffix(before, "|") && !strings.HasSuffix(before, "||"):
		return true
	}
	return strings.HasPrefix(after, ":") && (strings.HasSuffix(before, "{") || strings.HasSuffix(before, ","))
}
