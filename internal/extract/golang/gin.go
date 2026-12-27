package golang

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

const ginImportPath = "github.com/gin-gonic/gin"

// ginRegistrations are the gin router methods that take handlers, each with the
// number of arguments before the first one.
var ginRegistrations = map[string]uint{
	"GET": 1, "POST": 1, "PUT": 1, "DELETE": 1, "PATCH": 1, "HEAD": 1, "OPTIONS": 1, "Any": 1,
	"Handle": 2, "Match": 2,
	"Use": 0, "NoRoute": 0, "NoMethod": 0,
}

// isGinHandler reports whether the value n is a handler or a middleware given to
// a gin router: gin calls it for each request, so the function that registers it
// is its caller. The receiver is not checked, as it is often a parameter of a
// type of the application that wraps a gin group.
func (w *walker) isGinHandler(n *sitter.Node) bool {
	args := n.Parent()
	if !w.importsGin || args.Kind() != "argument_list" {
		return false
	}
	fn := args.Parent().ChildByFieldName("function")
	if fn == nil || fn.Kind() != "selector_expression" {
		return false
	}
	before, ok := ginRegistrations[extract.Text(fn.ChildByFieldName("field"), w.source)]
	if !ok {
		return false
	}
	for i := uint(0); i < before; i++ {
		if arg := args.NamedChild(i); arg != nil && arg.Id() == n.Id() {
			return false
		}
	}
	return true
}
