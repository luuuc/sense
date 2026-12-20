package csharp

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// emitRegistrations writes a references edge from src to each type argument
// of a generic `Add*` / `TryAdd*` call: `services.AddScoped<IOrderService,
// OrderService>()`, `AddHostedService<Worker>()`, `AddDbContext<ShopContext>()`.
// The container builds those types, so no source calls them; the registration
// is the one place that names them. Literal only: `AddScoped(typeof(IFoo),
// typeof(Foo))` and assembly scanning emit nothing.
func (w *walker) emitRegistrations(n *sitter.Node, src string) error {
	fn := n.ChildByFieldName("function")
	if fn == nil || fn.Kind() != "member_access_expression" {
		return nil
	}
	name := fn.ChildByFieldName("name")
	if name == nil || name.Kind() != "generic_name" || !isRegistration(extract.Text(name.NamedChild(0), w.source)) {
		return nil
	}
	line := extract.Line(n.StartPosition())
	args := name.NamedChild(1)
	for i := uint(0); i < args.NamedChildCount(); i++ {
		typ := typeName(args.NamedChild(i), w.source)
		if typ == "" {
			continue
		}
		if err := w.emit.Edge(extract.EmittedEdge{
			SourceQualified: src,
			TargetQualified: typ,
			Kind:            model.EdgeReferences,
			Line:            &line,
			Confidence:      extract.ConfidenceStatic,
		}); err != nil {
			return err
		}
	}
	return nil
}

// isRegistration reports a container registration method by its name.
func isRegistration(method string) bool {
	return strings.HasPrefix(method, "Add") || strings.HasPrefix(method, "TryAdd")
}
