// Package markup finds the tags, attributes, embedded expressions and script
// blocks of a template file. It is a scanner, not a parser: it knows where
// things start and end, never what they mean. Each framework's extractor reads
// the result by its own rules.
package markup

import (
	"bytes"
	"strings"
)

// Span is a range of bytes in the source.
type Span struct{ Start, End int }

// Text returns the bytes of a span.
func (s Span) Text(src []byte) string { return string(src[s.Start:s.End]) }

// Attr is one attribute. Value has no quotes, and is empty for a bare name. A
// `{...}` that stands without a name has Name "" and keeps its braces in Value.
type Attr struct {
	Name  string
	At    int
	Value Span
}

// Tag is one opening tag.
type Tag struct {
	Name  string
	At    int
	Attrs []Attr
}

// Block is a <script>: its tag and what it holds.
type Block struct {
	Tag
	Body Span
}

// Document is what Scan finds, each list in source order. Text holds the spans
// between tags, Styles what each <style> holds.
type Document struct {
	Scripts []Block
	Styles  []Span
	Tags    []Tag
	Text    []Span
}

// Scan reads a template. With braces, a `{...}` is one expression wherever it
// stands, so a `<` or a quote inside it is not markup.
func Scan(src []byte, braces bool) Document {
	s := scanner{src: src, braces: braces}
	for s.at < len(src) {
		s.text()
		s.markup()
	}
	return s.doc
}

type scanner struct {
	src    []byte
	at     int
	braces bool
	doc    Document
}

// text moves to the next tag or comment.
func (s *scanner) text() {
	start := s.at
	for s.at < len(s.src) && !s.atMarkup() {
		s.at = s.step(s.at)
	}
	if s.at > start {
		s.doc.Text = append(s.doc.Text, Span{start, s.at})
	}
}

// atMarkup reports whether a tag, a closing tag or a comment starts here.
func (s *scanner) atMarkup() bool {
	if s.src[s.at] != '<' || s.at+1 == len(s.src) {
		return false
	}
	next := s.src[s.at+1]
	return next == '/' || next == '!' || isLetter(next)
}

// step returns the index after the byte at i, or after the expression there.
func (s *scanner) step(i int) int {
	if s.braces && s.src[i] == '{' {
		if end := Closing(s.src, i); end > 0 {
			return end + 1
		}
	}
	return i + 1
}

func (s *scanner) markup() {
	rest := s.src[s.at:]
	switch {
	case len(rest) == 0:
	case bytes.HasPrefix(rest, []byte("<!--")):
		s.skipPast("-->")
	case rest[1] == '/' || rest[1] == '!':
		s.skipPast(">")
	default:
		s.tag()
	}
}

// skipPast moves after the next occurrence of text, or to the end.
func (s *scanner) skipPast(text string) {
	if i := bytes.Index(s.src[s.at:], []byte(text)); i >= 0 {
		s.at += i + len(text)
		return
	}
	s.at = len(s.src)
}

func (s *scanner) tag() {
	tag := Tag{At: s.at}
	s.at++
	tag.Name = s.until(func(c byte) bool { return isSpace(c) || c == '>' || c == '/' })
	closed := false
	for s.at < len(s.src) && s.src[s.at] != '>' {
		c := s.src[s.at]
		closed = c == '/'
		if closed || isSpace(c) {
			s.at++
			continue
		}
		tag.Attrs = append(tag.Attrs, s.attr())
	}
	s.at = min(s.at+1, len(s.src))
	switch lower := strings.ToLower(tag.Name); {
	case closed || (lower != "script" && lower != "style"):
		s.doc.Tags = append(s.doc.Tags, tag)
	default:
		body := Span{Start: s.at}
		s.skipPast("</" + tag.Name)
		body.End = max(body.Start, s.at-len(tag.Name)-2)
		s.skipPast(">")
		if lower == "script" {
			s.doc.Scripts = append(s.doc.Scripts, Block{Tag: tag, Body: body})
		} else {
			s.doc.Styles = append(s.doc.Styles, body)
		}
	}
}

// attr reads one attribute, and always moves forward.
func (s *scanner) attr() Attr {
	a := Attr{At: s.at}
	if end := s.step(s.at); end > s.at+1 {
		a.Value = Span{s.at, end}
		s.at = end
		return a
	}
	s.at++
	s.until(func(c byte) bool { return isSpace(c) || c == '>' || c == '/' || c == '=' })
	a.Name = string(s.src[a.At:s.at])
	if s.at == len(s.src) || s.src[s.at] != '=' {
		return a
	}
	s.at++
	if s.at < len(s.src) && (s.src[s.at] == '"' || s.src[s.at] == '\'') {
		quote := s.src[s.at]
		s.at++
		a.Value.Start = s.at
		s.until(func(c byte) bool { return c == quote })
		a.Value.End = s.at
		s.at = min(s.at+1, len(s.src))
		return a
	}
	a.Value.Start = s.at
	s.until(func(c byte) bool { return isSpace(c) || c == '>' })
	a.Value.End = s.at
	return a
}

// until moves to the first byte that ends what is being read, and returns what
// came before it.
func (s *scanner) until(ends func(byte) bool) string {
	start := s.at
	for s.at < len(s.src) && !ends(s.src[s.at]) {
		s.at = min(s.step(s.at), len(s.src))
	}
	return string(s.src[start:s.at])
}

// Closing returns the index of the brace that closes the one at open, or -1.
// Braces inside strings, regular expressions and comments do not count.
func Closing(src []byte, open int) int {
	depth := 0
	for i := open; i < len(src); i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return i
			}
		case '"', '\'', '`', '/':
			if i = skipQuoted(src, i); i < 0 {
				return -1
			}
		}
	}
	return -1
}

// skipQuoted returns the index of the last byte of the string, regular
// expression or comment that starts at i, i itself when none does, or -1 when
// it has no end. Only a template string or a comment goes past its line, so a
// stray quote hides no more than that.
func skipQuoted(src []byte, i int) int {
	quote := src[i]
	if quote == '/' && !startsRegexp(src, i) {
		return skipComment(src, i)
	}
	for j := i + 1; j < len(src); j++ {
		switch {
		case src[j] == '\\':
			j++
		case src[j] == quote:
			return j
		case src[j] == '\n' && quote != '`':
			return i
		case quote == '`' && src[j] == '$' && j+1 < len(src) && src[j+1] == '{':
			if j = Closing(src, j+1); j < 0 {
				return -1
			}
		}
	}
	return -1
}

// startsRegexp tells a regular expression from a division and a comment by what
// stands before it.
func startsRegexp(src []byte, i int) bool {
	if i+1 < len(src) && (src[i+1] == '/' || src[i+1] == '*') {
		return false
	}
	before := bytes.TrimRight(src[:i], " \t\r\n")
	return len(before) > 0 && bytes.IndexByte([]byte("(,=:[!&|?;"), before[len(before)-1]) >= 0
}

func skipComment(src []byte, i int) int {
	end := ""
	switch {
	case bytes.HasPrefix(src[i:], []byte("//")):
		end = "\n"
	case bytes.HasPrefix(src[i:], []byte("/*")):
		end = "*/"
	default:
		return i
	}
	if n := bytes.Index(src[i+2:], []byte(end)); n >= 0 {
		return i + 2 + n + len(end) - 1
	}
	return -1
}

// Braced returns the contents of each `{...}` in a span.
func Braced(src []byte, in Span) []Span {
	var out []Span
	for i := in.Start; i < in.End; i++ {
		if src[i] != '{' {
			continue
		}
		if end := Closing(src[:in.End], i); end > 0 {
			out = append(out, Span{i + 1, end})
			i = end
		}
	}
	return out
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
