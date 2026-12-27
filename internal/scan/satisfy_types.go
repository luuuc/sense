package scan

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strings"

	"github.com/luuuc/sense/internal/model"
)

// goAliasSnippet matches the declaration of a type alias, `type A = b.C`.
var goAliasSnippet = regexp.MustCompile(`^(?:type\s+)?(\w+)(?:\[[^=]*\])?\s*=`)

// goAliases returns the names the Go files declare as aliases. An alias is the
// same type as another name, so a method written with one tells nothing.
func goAliases(syms []model.Symbol, goFiles map[int64]bool) map[string]bool {
	out := map[string]bool{}
	for i := range syms {
		s := &syms[i]
		if goFiles[s.FileID] && s.Kind != model.KindMethod && s.Kind != model.KindFunction && s.Kind != model.KindConstant {
			if m := goAliasSnippet.FindStringSubmatch(s.Snippet); m != nil {
				out[m[1]] = true
			}
		}
	}
	return out
}

// isGenericGoType reports whether the declaration names type parameters, which
// stand for any type in its methods.
func isGenericGoType(s model.Symbol) bool {
	_, after, found := strings.Cut(s.Snippet, s.Name)
	return found && strings.HasPrefix(after, "[")
}

// methodShape is the arity of a method and, when all of them can be read, the
// types of its parameters and results: GetByID(ctx, uint64, string) (*Model,
// error) is not GetByID(ctx, uint64, string) (*Skill, error).
func methodShape(snippet string, aliases map[string]bool) arity {
	a := parseMethodArity(snippet)
	if a.known {
		a.types = methodTypes(snippet, aliases)
	}
	return a
}

// methodTypes returns the types of a method's parameters and results, without
// their packages: each file may import one under a name of its own. It is empty
// when any of them could have another name.
func methodTypes(snippet string, aliases map[string]bool) string {
	fn := parseMethod(strings.TrimSpace(snippet))
	if fn == nil {
		return ""
	}
	t := typeWriter{aliases: aliases}
	t.fields(fn.Params)
	t.out.WriteString("->")
	t.fields(fn.Results)
	if t.unknown {
		return ""
	}
	return t.out.String()
}

// parseMethod parses the declaration of a method, or its line in an interface.
// It returns nil for one that is cut off, and for one of a generic type.
func parseMethod(s string) *ast.FuncType {
	if !strings.HasPrefix(s, "func") {
		expr, err := parser.ParseExpr("interface{" + s + "\n}")
		if err != nil {
			return nil
		}
		iface, ok := expr.(*ast.InterfaceType)
		if !ok || len(iface.Methods.List) != 1 {
			return nil
		}
		fn, _ := iface.Methods.List[0].Type.(*ast.FuncType)
		return fn
	}
	if strings.HasSuffix(s, "{") {
		s += "}"
	}
	file, err := parser.ParseFile(token.NewFileSet(), "", "package p\n"+s, parser.SkipObjectResolution)
	if err != nil || len(file.Decls) != 1 {
		return nil
	}
	fn, ok := file.Decls[0].(*ast.FuncDecl)
	if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 {
		return nil
	}
	recv := fn.Recv.List[0].Type
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	if _, plain := recv.(*ast.Ident); !plain {
		return nil
	}
	return fn.Type
}

// typeWriter writes types so that two are equal when their texts are.
type typeWriter struct {
	aliases map[string]bool
	out     strings.Builder
	unknown bool
}

// fields writes one type per parameter: `a, b string` is two.
func (t *typeWriter) fields(list *ast.FieldList) {
	if list == nil {
		return
	}
	for _, f := range list.List {
		for range max(1, len(f.Names)) {
			t.expr(f.Type)
			t.out.WriteByte(',')
		}
	}
}

// goSameType maps the predeclared aliases to what they stand for.
var goSameType = map[string]string{"byte": "uint8", "rune": "int32"}

func (t *typeWriter) name(name string) {
	if t.aliases[name] {
		t.unknown = true
	}
	if same, ok := goSameType[name]; ok {
		name = same
	}
	t.out.WriteString(name)
}

func (t *typeWriter) expr(e ast.Expr) {
	switch x := e.(type) {
	case *ast.Ident:
		t.name(x.Name)
	case *ast.SelectorExpr:
		t.name(x.Sel.Name)
	case *ast.StarExpr:
		t.out.WriteByte('*')
		t.expr(x.X)
	case *ast.Ellipsis:
		t.out.WriteString("...")
		t.expr(x.Elt)
	case *ast.ArrayType:
		if x.Len != nil {
			t.unknown = true // the length may be a constant
			return
		}
		t.out.WriteString("[]")
		t.expr(x.Elt)
	case *ast.MapType:
		t.out.WriteString("map[")
		t.expr(x.Key)
		t.out.WriteByte(']')
		t.expr(x.Value)
	case *ast.FuncType:
		t.out.WriteString("func(")
		t.fields(x.Params)
		t.out.WriteString("->")
		t.fields(x.Results)
		t.out.WriteByte(')')
	case *ast.InterfaceType:
		t.unknown = t.unknown || len(x.Methods.List) > 0
		t.out.WriteString("any")
	default: // a channel, a generic type, a struct written in place
		t.unknown = true
	}
}
