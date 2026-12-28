package dart

import (
	"strings"
	"unicode"
	"unicode/utf8"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// types.go reads written types. One is kept as its name and arguments, `?` and
// import prefixes dropped: `Map<String, List<o.Order>?>` is
// "Map<String,List<Order>>". A function's is Function with what it returns,
// `Order Function(int)` being "Function<Order>", and a record's is "".

// types reads the types written among nodes, in order. The grammar puts a
// type's arguments beside its name.
func (w *walker) types(nodes []*sitter.Node) []string {
	var out []string
	for i, n := range nodes {
		switch n.Kind() {
		case "type_identifier":
			if i > 0 && nodes[i-1].Kind() == "type_identifier" && w.source[nodes[i-1].EndByte()] == '.' {
				out[len(out)-1] = w.text(n) // `o.Order`
				continue
			}
			out = append(out, w.text(n))
		case "type_arguments":
			if len(out) > 0 {
				out[len(out)-1] += "<" + strings.Join(w.types(namedChildren(n)), ",") + ">"
			}
		case "function_type":
			out = append(out, "Function<"+firstType(w.types(namedChildren(n)))+">")
		case "record_type", "void_type":
			out = append(out, "")
		}
	}
	return out
}

// typeParameters reads `<T extends Order, U>` as "T:Order" and "U".
func (w *walker) typeParameters(n *sitter.Node) []string {
	var out []string
	for _, p := range namedChildren(n) {
		if p.Kind() != "type_parameter" {
			continue
		}
		name := w.text(firstOf(p, "type_identifier"))
		if bound := firstType(w.types(namedChildren(firstOf(p, "type_bound")))); bound != "" {
			name += ":" + bound
		}
		out = append(out, name)
	}
	return out
}

// importedAs separates the file an import names from the prefix it is read
// under, in extract.DartFile.
const importedAs = " as "

// SplitImport separates the two.
func SplitImport(imported string) (uri, prefix string) {
	uri, prefix, _ = strings.Cut(imported, importedAs)
	return uri, prefix
}

func firstType(types []string) string {
	if len(types) == 0 {
		return ""
	}
	return types[0]
}

// typeName is a type without its arguments.
func typeName(t string) string {
	name, _, _ := strings.Cut(t, "<")
	return name
}

// SplitType separates a type's name from its arguments.
func SplitType(t string) (name string, args []string) {
	name, rest, ok := strings.Cut(t, "<")
	if !ok {
		return name, nil
	}
	rest = strings.TrimSuffix(rest, ">")
	depth, start := 0, 0
	for i, r := range rest {
		switch r {
		case '<':
			depth++
		case '>':
			depth--
		case ',':
			if depth == 0 {
				args, start = append(args, rest[start:i]), i+1
			}
		}
	}
	return name, append(args, rest[start:])
}

// typeNames lists every name in a type: what a field of that type holds.
func typeNames(t string) []string {
	return strings.FieldsFunc(t, func(r rune) bool { return r == '<' || r == '>' || r == ',' })
}

func dropEmpty(list []string) []string {
	out := list[:0]
	for _, s := range list {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func startsUpper(name string) bool {
	r, _ := utf8.DecodeRuneInString(strings.TrimLeft(name, "_"))
	return unicode.IsUpper(r)
}
