package csharp

import (
	"maps"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// declaresParameters matches the bodies inside a method that bring their own
// parameters into scope.
func declaresParameters(kind string) bool {
	switch kind {
	case "lambda_expression", "anonymous_method_expression", "local_function_statement":
		return true
	}
	return false
}

// withParameters returns the receiver-type table for n's body: members, with
// each parameter n declares laid over it. A parameter with a written type is
// a witness like a field (`(LeaseHandler handler) => handler.GetHistory()`);
// one with none (`int count`, the implicit `x => ...`) hides a field of its
// name, as it does in C#. members itself comes back when n declares nothing.
func withParameters(n *sitter.Node, members map[string]string, source []byte) map[string]string {
	params := n.ChildByFieldName("parameters")
	if params == nil {
		return members
	}
	out := make(map[string]string, len(members))
	maps.Copy(out, members)
	if params.Kind() == "implicit_parameter" { // `x => ...`
		delete(out, extract.Text(params, source))
		return out
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		name := extract.Text(p.ChildByFieldName("name"), source)
		delete(out, name)
		if typ := typeName(p.ChildByFieldName("type"), source); typ != "" && name != "" {
			out[name] = typ
		}
	}
	return out
}
