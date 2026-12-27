package java

import (
	"slices"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// Imports lists the types a file imports, `import a.b.C` under the alias C
// and `import a.b.*` under none, for the resolver to tell same-named classes
// apart (internal/resolve/java.go). A static import may bring
// nested types too.
func Imports(root *sitter.Node, source []byte) []extract.Using {
	var out []extract.Using
	for _, n := range children(root) {
		if n.Kind() != "import_declaration" {
			continue
		}
		using := extract.Using{Target: extract.Text(firstChild(n), source)}
		if childOfKind(n, "asterisk") == nil {
			using.Alias = using.Target[strings.LastIndex(using.Target, ".")+1:]
		}
		if hasToken(n, "static") && using.Alias != "" && !IsTypeName(using.Alias) {
			continue
		}
		out = append(out, using)
	}
	return out
}

// hasToken reports whether n holds the keyword itself.
func hasToken(n *sitter.Node, keyword string) bool {
	for i := uint(0); i < n.ChildCount(); i++ {
		if n.Child(i).Kind() == keyword {
			return true
		}
	}
	return false
}

// imported spells out a written type by the import that names it:
// `Outer.Inner` is a.b.Outer.Inner under `import a.b.Outer`. A member's type
// is read from other files, which do not have these imports. For a type none
// names, stars lists the packages imported whole.
func (w *walker) imported(typ string) (full, stars string) {
	head, _, _ := strings.Cut(typ, ".")
	i := slices.IndexFunc(w.imports, func(u extract.Using) bool { return u.Alias != "" && u.Alias == head })
	if i >= 0 {
		return w.imports[i].Target + typ[len(head):], ""
	}
	if typ == "" {
		return "", ""
	}
	var packages []string
	for _, u := range w.imports {
		if u.Alias == "" {
			packages = append(packages, u.Target)
		}
	}
	return typ, strings.Join(packages, " ")
}
