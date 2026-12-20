package csharp

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// Mediator dispatch (MediatR, and look-alikes such as Grand.Mediator): a
// handler names the message it handles only in its base list, and a sender
// names it only by `new`. Both meet at a synthetic mediator:<Message> symbol:
// the handler emits it plus an edge to its Handle, and a literal
// `Send(new M(...))` or `Publish(new M(...))` emits an edge to it. Literal
// only: `Send(cmd)` emits nothing. The message is keyed by its simple name.

// mediatorHandlerBases are the generic interfaces whose first type argument
// is the message a class handles.
var mediatorHandlerBases = map[string]bool{"IRequestHandler": true, "INotificationHandler": true}

// mediatorSendNames are the mediator methods that dispatch their argument.
var mediatorSendNames = map[string]bool{"Send": true, "Publish": true}

// emitHandledMessages emits mediator:<Message> and its edge to the class's
// Handle for every closed handler base in the class's base list.
func (w *walker) emitHandledMessages(class *sitter.Node, qualified string) error {
	params := typeParameters(class, w.source)
	for _, msg := range w.handledMessages(class) {
		if params[msg] {
			continue // an open generic handler handles no message in particular
		}
		if err := w.emitMediatorHandler(class, msg, qualified+".Handle"); err != nil {
			return err
		}
	}
	return nil
}

// handledMessages reads the message of each handler base:
// `IRequestHandler<PlaceOrder, bool>` and `MediatR.INotificationHandler<OrderPlaced>`.
func (w *walker) handledMessages(class *sitter.Node) []string {
	var out []string
	for i := uint(0); i < class.NamedChildCount(); i++ {
		bases := class.NamedChild(i)
		if bases.Kind() != "base_list" {
			continue
		}
		for j := uint(0); j < bases.NamedChildCount(); j++ {
			if msg := w.handlerMessage(bases.NamedChild(j)); msg != "" {
				out = append(out, msg)
			}
		}
	}
	return out
}

// handlerMessage returns the message a handler base handles, or "".
func (w *walker) handlerMessage(base *sitter.Node) string {
	if base.Kind() == "qualified_name" {
		base = base.ChildByFieldName("name")
	}
	if base == nil || base.Kind() != "generic_name" || base.NamedChildCount() < 2 {
		return ""
	}
	if !mediatorHandlerBases[extract.Text(base.NamedChild(0), w.source)] {
		return ""
	}
	return lastSegment(typeName(base.NamedChild(1).NamedChild(0), w.source))
}

// emitMediatorHandler emits the synthetic once per file, then its edge to handle.
func (w *walker) emitMediatorHandler(at *sitter.Node, msg, handle string) error {
	qualified := extract.PrefixMediator + msg
	line := extract.Line(at.StartPosition())
	if !w.synthetics[qualified] {
		w.synthetics[qualified] = true
		if err := w.emit.Symbol(extract.EmittedSymbol{
			Name: msg, Qualified: qualified, Kind: model.KindConstant,
			Visibility: "public", LineStart: line, LineEnd: line,
		}); err != nil {
			return err
		}
	}
	if w.namespace != "" {
		handle = w.namespace + "." + handle
	}
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified: qualified,
		TargetQualified: handle,
		Kind:            model.EdgeCalls,
		Line:            &line,
		Confidence:      extract.ConfidenceConvention,
	})
}

// emitMediatorSend emits the edge from a literal Send or Publish to the
// message's mediator symbol, and nothing for any other invocation.
func (w *walker) emitMediatorSend(n *sitter.Node, src string) error {
	msg := w.sentMessage(n)
	if msg == "" {
		return nil
	}
	line := extract.Line(n.StartPosition())
	return w.emit.Edge(extract.EmittedEdge{
		SourceQualified: src,
		TargetQualified: extract.PrefixMediator + msg,
		Kind:            model.EdgeCalls,
		Line:            &line,
		Confidence:      extract.ConfidenceConvention,
	})
}

// sentMessage returns M for `x.Send(new M(...))` or `x.Publish<T>(new M {...})`.
func (w *walker) sentMessage(n *sitter.Node) string {
	fn := n.ChildByFieldName("function")
	if fn == nil || fn.Kind() != "member_access_expression" {
		return ""
	}
	name := fn.ChildByFieldName("name")
	if name != nil && name.Kind() == "generic_name" {
		name = name.NamedChild(0)
	}
	if !mediatorSendNames[extract.Text(name, w.source)] {
		return ""
	}
	args := n.ChildByFieldName("arguments")
	if args == nil || args.NamedChildCount() == 0 || args.NamedChild(0).NamedChildCount() == 0 {
		return ""
	}
	// The expression is the argument's last child: `request: new M()` puts
	// the name first.
	arg := args.NamedChild(0)
	created := arg.NamedChild(arg.NamedChildCount() - 1)
	if created.Kind() != "object_creation_expression" {
		return ""
	}
	return lastSegment(typeName(created.ChildByFieldName("type"), w.source))
}

// typeParameters lists a class's own type parameters (`TReq` in Handler<TReq>).
func typeParameters(class *sitter.Node, source []byte) map[string]bool {
	params := map[string]bool{}
	for i := uint(0); i < class.NamedChildCount(); i++ {
		list := class.NamedChild(i)
		if list.Kind() != "type_parameter_list" {
			continue
		}
		for j := uint(0); j < list.NamedChildCount(); j++ {
			params[extract.Text(list.NamedChild(j), source)] = true
		}
	}
	return params
}

func lastSegment(s string) string { return s[strings.LastIndex(s, ".")+1:] }
