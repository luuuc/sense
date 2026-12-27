package php

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// Symfony calls a message handler or an event listener by the class of the
// object it was sent. The sender names only that class (`dispatch(new X())`)
// and the receiver declares it, so both meet at a synthetic
// symfony-dispatch:<X> symbol: the receiver's file emits it plus an edge to
// the method, and a dispatch emits an edge to it.
//
// Followed: `#[AsMessageHandler]`, MessageHandlerInterface,
// `#[AsEventListener]` and getSubscribedEvents, read from literals only. The
// class must match exactly: a listener of a parent class is not linked to a
// child that is sent. An event sent or heard by a name ('kernel.request',
// OrderEvents::SAVED) emits nothing.

const (
	symfonyMessageHandler     = `Symfony\Component\Messenger\Attribute\AsMessageHandler`
	symfonyEventListener      = `Symfony\Component\EventDispatcher\Attribute\AsEventListener`
	symfonyHandlerInterface   = `Symfony\Component\Messenger\Handler\MessageHandlerInterface`
	symfonySubscriptionMethod = "getSubscribedEvents"
)

// symfonyReceivers maps a receiver attribute to its argument that names what
// it receives.
var symfonyReceivers = map[string]string{
	symfonyMessageHandler: "handles",
	symfonyEventListener:  "event",
}

// received is one class an attribute, interface or map sends to a method.
type received struct{ sent, method string }

// emitSymfonyReceivers links every message and event the class receives to the
// method that gets it.
func (w *walker) emitSymfonyReceivers(class *sitter.Node, qualified string) error {
	methods := w.methodNodes(class.ChildByFieldName("body"))
	found := w.attributeReceives(class, "__invoke", methods)
	if w.implements(class, symfonyHandlerInterface) {
		found = append(found, w.receivesFirstParam("__invoke", methods)...)
	}
	for _, m := range methods {
		name := extract.Text(m.ChildByFieldName("name"), w.source)
		found = append(found, w.attributeReceives(m, name, methods)...)
		if name == symfonySubscriptionMethod {
			found = append(found, w.subscribedEvents(m)...)
		}
	}
	done := map[received]bool{}
	for _, r := range found {
		if done[r] {
			continue
		}
		done[r] = true
		if err := w.emitSyntheticEdge(class, extract.PrefixSymfonyDispatch+r.sent, leafName(r.sent), qualified+`\`+r.method); err != nil {
			return err
		}
	}
	return nil
}

// classLiteral reads `X::class` and nothing else: X::SAVED is a name, not X.
func (w *walker) classLiteral(n *sitter.Node) string {
	if n.Kind() != "class_constant_access_expression" || extract.Text(n.NamedChild(1), w.source) != "class" {
		return ""
	}
	return w.classConstant(n)
}

// methodNodes lists the methods a class body declares, in order.
func (w *walker) methodNodes(body *sitter.Node) []*sitter.Node {
	if body == nil {
		return nil
	}
	var out []*sitter.Node
	for i := uint(0); i < body.NamedChildCount(); i++ {
		if m := body.NamedChild(i); m.Kind() == "method_declaration" {
			out = append(out, m)
		}
	}
	return out
}

// implements reports whether the class names the interface itself.
func (w *walker) implements(class *sitter.Node, iface string) bool {
	clause := firstChildKind(class, "class_interface_clause")
	if clause == nil {
		return false
	}
	for i := uint(0); i < clause.NamedChildCount(); i++ {
		if w.resolveName(extract.Text(clause.NamedChild(i), w.source)) == iface {
			return true
		}
	}
	return false
}

// attributeReceives reads the receiver attributes on a class or a method.
// method is the one called when the attribute names no other.
func (w *walker) attributeReceives(n *sitter.Node, method string, methods []*sitter.Node) []received {
	var out []received
	_ = extract.WalkNamedDescendants(firstChildKind(n, "attribute_list"), "attribute", func(a *sitter.Node) error {
		sentArg, ok := symfonyReceivers[w.resolveName(extract.Text(a.NamedChild(0), w.source))]
		if !ok {
			return nil
		}
		target := method
		if named := w.stringLiteral(w.attributeArg(a, "method", -1)); isMethodIdent(named) {
			target = named
		}
		position := -1
		if sentArg == "event" {
			position = 0
		}
		if sent := w.attributeArg(a, sentArg, position); sent != nil {
			if class := w.classLiteral(sent); class != "" {
				out = append(out, received{class, target})
			}
			return nil
		}
		out = append(out, w.receivesFirstParam(target, methods)...)
		return nil
	})
	return out
}

// attributeArg returns the value of an attribute's argument, given by name or
// at a position (-1 for by name only), or nil.
func (w *walker) attributeArg(attribute *sitter.Node, name string, position int) *sitter.Node {
	args := attribute.ChildByFieldName("parameters")
	if args == nil {
		return nil
	}
	for i := uint(0); i < args.NamedChildCount(); i++ {
		arg := args.NamedChild(i)
		written := arg.ChildByFieldName("name")
		if (written == nil && int(i) == position) || (written != nil && extract.Text(written, w.source) == name) {
			return arg.NamedChild(arg.NamedChildCount() - 1)
		}
	}
	return nil
}

// receivesFirstParam reads what a method receives from the type of its first
// parameter: one class, or each class of a union.
func (w *walker) receivesFirstParam(method string, methods []*sitter.Node) []received {
	for _, m := range methods {
		if extract.Text(m.ChildByFieldName("name"), w.source) != method {
			continue
		}
		param := m.ChildByFieldName("parameters").NamedChild(0)
		if param == nil {
			return nil
		}
		var out []received
		_ = extract.WalkNamedDescendants(param, "named_type", func(t *sitter.Node) error {
			out = append(out, received{w.resolveName(extract.Text(t, w.source)), method})
			return nil
		})
		return out
	}
	return nil
}

// subscribedEvents reads the `Event::class => ...` pairs a
// getSubscribedEvents method writes.
func (w *walker) subscribedEvents(method *sitter.Node) []received {
	var out []received
	_ = extract.WalkNamedDescendants(method.ChildByFieldName("body"), "array_element_initializer", func(pair *sitter.Node) error {
		if pair.NamedChildCount() != 2 {
			return nil
		}
		event := w.classLiteral(pair.NamedChild(0))
		if event == "" {
			return nil
		}
		for _, name := range w.subscribedMethods(pair.NamedChild(1)) {
			out = append(out, received{event, name})
		}
		return nil
	})
	return out
}

// subscribedMethods reads the method names of one subscription: 'm',
// ['m', priority], or a list of those.
func (w *walker) subscribedMethods(n *sitter.Node) []string {
	if name := w.stringLiteral(n); isMethodIdent(name) {
		return []string{name}
	}
	if n.Kind() != "array_creation_expression" {
		return nil
	}
	var out []string
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if value := singleInit(n.NamedChild(i)); value != nil {
			out = append(out, w.subscribedMethods(value)...)
		}
	}
	return out
}

// emitSymfonyDispatch links `x.dispatch(new X())` to what X is sent to.
func (w *walker) emitSymfonyDispatch(n *sitter.Node, src, name string) error {
	if name != "dispatch" {
		return nil
	}
	sent := w.dispatchedClass(n)
	if sent == "" {
		return nil
	}
	return w.callEdge(n, src, extract.PrefixSymfonyDispatch+sent, extract.ConfidenceConvention)
}

// dispatchedClass returns the class a dispatch call is received by, or "". A
// second argument that is a name replaces the object's class; Messenger's
// second argument is a list of stamps and replaces nothing.
func (w *walker) dispatchedClass(n *sitter.Node) string {
	switch name := argExpr(n, 1); {
	case name == nil:
	case name.Kind() == "class_constant_access_expression":
		return w.classLiteral(name)
	case name.Kind() == "string" || name.Kind() == "encapsed_string":
		return ""
	}
	switch sent := argExpr(n, 0); {
	case sent == nil:
	case sent.Kind() == "object_creation_expression":
		return w.creationType(sent, "")
	case sent.Kind() == "variable_name":
		return w.created[extract.Text(sent.NamedChild(0), w.source)]
	}
	return ""
}
