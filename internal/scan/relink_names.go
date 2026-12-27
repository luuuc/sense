package scan

import (
	"bytes"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/extract/ruby"
	"github.com/luuuc/sense/internal/model"
)

// relink_names.go finds the files that name a changed symbol, in whichever
// spelling their language allows.

// nameSet is a set of symbol names, as written and folded (see foldName).
type nameSet struct {
	exact, folded map[string]bool
	// first holds the first byte of every folded name. Folding a word changes
	// its case and its end, so most words are ruled out without folding them.
	first *[256]bool
}

func newNameSet() nameSet {
	return nameSet{exact: map[string]bool{}, folded: map[string]bool{}, first: new([256]bool)}
}

// add adds the last word of a qualified name.
func (n nameSet) add(qualified string) {
	if w := lastWord(qualified); w != "" {
		n.exact[w] = true
		if f := foldName(w); f != "" {
			n.folded[f] = true
			n.first[f[0]] = true
		}
	}
}

// restActions are the actions that "resources :orders" routes without naming
// them.
var restActions = map[string]bool{"index": true, "show": true, "new": true, "create": true, "edit": true, "update": true, "destroy": true}

// addImplied adds the words that lead to a symbol without naming it: a test's name
// to its class, a Rails route to a controller's action, the queueing of a job to
// its perform, and in Laravel a route to __invoke, and events, jobs and middleware
// to handle.
func (n nameSet) addImplied(qualified string) {
	class, method, _ := strings.Cut(qualified, "#")
	switch {
	case method == "" && !strings.Contains(qualified, `\`):
		n.exact[lastWord(class)+"Test"] = true
	case restActions[method] && strings.HasSuffix(class, "Controller"):
		n.exact["resources"], n.exact["resource"] = true, true
	case method == "perform":
		for word := range ruby.EnqueueMethods() {
			n.exact[word] = true
		}
	case strings.HasSuffix(qualified, `\handle`):
		for _, word := range []string{"listen", "dispatch", "middlewareAliases", "routeMiddleware"} {
			n.exact[word] = true
		}
	case strings.HasSuffix(qualified, `\__invoke`):
		n.exact["Route"] = true
	}
}

// canChange reports whether a link or parent of the file goes through one of
// the names. Most files that mention a common one only use the word.
func (n nameSet) canChange(fr *fileResult) bool {
	if bindsByImport(fr.Language) {
		return true
	}
	members := map[string]bool{}
	for _, s := range fr.Symbols {
		if s.Kind == model.KindMethod || s.Kind == model.KindFunction {
			members[s.Qualified] = true
		}
		if n.exact[lastWord(s.ParentQualified)] {
			return true
		}
	}
	return slices.ContainsFunc(fr.Edges, func(e extract.EmittedEdge) bool {
		// A member is looked up from the type around the source, not by the
		// source's own name.
		around := e.SourceQualified
		if members[around] {
			around = strings.TrimSuffix(around, lastWord(around))
		}
		return n.holdsWordOf(e.TargetQualified) || n.holdsWordOf(around) || n.holdsWordOf(e.FieldChain)
	})
}

func (n nameSet) holdsWordOf(qualified string) bool {
	for word := range strings.FieldsFuncSeq(qualified, func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if n.exact[word] {
			return true
		}
	}
	return false
}

// foldsNames reports whether a file's language can name a symbol by another
// spelling: `has_many :orders` is Order, `resources :orders` OrdersController,
// data-controller="user-form" UserFormController, and WorkPackagesController
// goes with WorkPackage (naming.go).
func foldsNames(rel string) bool {
	ex := extensionOf(rel)
	if ex == nil {
		return false
	}
	switch ex.Language() {
	case "ruby", "erb", "python", "javascript", "typescript", "tsx":
		return true
	}
	return false
}

// mentionedIn reports whether source holds one of the names as a word. With
// folds, a word also matches by its folded form, alone or joined to the next by
// a hyphen.
func (n nameSet) mentionedIn(source []byte, folds bool) bool {
	callsSuper := bytes.Contains(source, []byte("super"))
	seen := map[string]bool{}
	for i := 0; i < len(source); {
		if !isWordByte(source[i]) {
			i++
			continue
		}
		start := i
		for i < len(source) && isWordByte(source[i]) {
			i++
		}
		word := source[start:i]
		if !callsSuper && definesMethod(source[:start]) {
			continue
		}
		if n.exact[string(word)] {
			return true
		}
		if !folds || !n.canFold(word) || seen[string(word)] {
			continue
		}
		seen[string(word)] = true
		if n.startsFolded(source[start:], len(word)) {
			return true
		}
	}
	return false
}

// startsFolded reports whether the first word of text, of the given length,
// matches by its folded form, alone or joined to the next by a hyphen.
func (n nameSet) startsFolded(text []byte, length int) bool {
	if n.folded[foldName(string(text[:length]))] {
		return true
	}
	joined := length+1 < len(text) && text[length] == '-' && isWordByte(text[length+1])
	return joined && n.folded[foldName(hyphened(text))]
}

// definesMethod reports whether the text before a word makes it the name of a
// method being defined. It links to nothing, unless the method calls super.
func definesMethod(before []byte) bool {
	return bytes.HasSuffix(before, []byte("def ")) || bytes.HasSuffix(before, []byte("def self."))
}

// canFold reports whether word starts like one of the folded names.
func (n nameSet) canFold(word []byte) bool {
	word = bytes.TrimLeft(word, "_")
	if len(word) == 0 {
		return false
	}
	b := word[0]
	if b >= 'A' && b <= 'Z' {
		b += 'a' - 'A'
	}
	return n.first[b] || b >= utf8.RuneSelf
}

// hyphened returns the run of words joined by single hyphens source starts with.
func hyphened(source []byte) string {
	for i, b := range source {
		joins := b == '-' && i+1 < len(source) && isWordByte(source[i+1])
		if !joins && !isWordByte(b) {
			return string(source[:i])
		}
	}
	return string(source)
}

func isWordByte(b byte) bool {
	switch {
	case 'a' <= b && b <= 'z', 'A' <= b && b <= 'Z', '0' <= b && b <= '9':
		return true
	}
	return b == '_' || b >= utf8.RuneSelf
}

// lastWord returns the last word of a qualified name: "total" for User#total?.
func lastWord(qualified string) string {
	end := len(qualified)
	for end > 0 && !isWordByte(qualified[end-1]) {
		end--
	}
	start := end
	for start > 0 && isWordByte(qualified[start-1]) {
		start--
	}
	return qualified[start:end]
}

var joinWords = strings.NewReplacer("_", "", "-", "")

// foldName reduces the spellings the extractors turn into one another to a
// common form: line_items, line-item and LineItemsController all give lineitem.
// It may join names that differ, which only costs a file read again.
func foldName(word string) string {
	w := strings.ToLower(joinWords.Replace(word))
	for _, role := range roleSuffixes {
		if stem := strings.TrimSuffix(w, strings.ToLower(role)); stem != "" && stem != w {
			w = stem
			break
		}
	}
	// To a fixed point, so statuses, status and Status agree.
	for {
		s := ruby.Singularize(w)
		if s == w || s == "" {
			return w
		}
		w = s
	}
}
