package dart

import (
	"maps"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// A chain is the way to a value, for the resolver to follow over the types of
// every file: a root, then the members to go through.
//
//	wallet.history.save()    wallet/history      a name of the class or file
//	this.pay.charge()        this/pay
//	order.pay()              :Order              a parameter `Order order`
//	(await load()).open()    load/await
//	for (final o in orders)  orders/[]
//	getIt.get<Cart>()        getIt/get<Cart>
//
// "" is a value nothing written tells the type of.
const (
	chainStep = "/"
	typeRoot  = ":"
	// Await and Element step to what a Future gives and what a collection holds.
	Await   = "await"
	Element = "[]"
)

// maxChain bounds a chain: a builder's, a hundred calls long, leads nowhere.
const maxChain = 300

func typed(t string) string {
	if t == "" {
		return ""
	}
	return typeRoot + t
}

func step(chain, name string) string {
	if chain == "" || name == "" || len(chain) > maxChain {
		return ""
	}
	return chain + chainStep + name
}

// locals maps the names a body binds to the chain of their value. One with no
// chain still hides the member of its name.
type locals map[string]string

// code is the body being read: the symbol it belongs to and the names bound.
type code struct {
	src    string
	locals locals
	// passedTo is the call whose arguments are being read.
	passedTo value
}

func (c code) inner() code {
	c.locals = maps.Clone(c.locals)
	return c
}

// value is what an expression has come to. While named is set it ends in a
// name whose use is not known yet: a call if arguments follow, else a read.
type value struct {
	chain    string
	named    string
	receiver string
	member   bool   // the name is read off a receiver
	prefix   string // an import's, waiting for the name it is on
	at       *sitter.Node
}

// opensScope are the nodes whose bindings end with them.
var opensScope = map[string]bool{
	"block": true, "if_statement": true, "for_statement": true, "while_statement": true, "do_statement": true,
	"try_statement": true, "switch_statement_case": true, "switch_statement_default": true,
	"switch_expression_case": true, "for_element": true, "if_element": true,
}

// notCode are the nodes that hold names and run nothing.
var notCode = map[string]bool{
	"type_identifier": true, "type_arguments": true, "nullable_type": true, "function_type": true,
	"record_type": true, "void_type": true, "annotation": true, "label": true, "type_test": true,
	"type_cast": true, "formal_parameter": true, "comment": true, "documentation_comment": true, "type_parameters": true,
}

// selectors are the nodes that go on from the expression before them.
var selectors = map[string]bool{
	"selector": true, "unconditional_assignable_selector": true, "conditional_assignable_selector": true,
	"cascade_selector": true, "cascade_section": true, "argument_part": true, "arguments": true, "index_selector": true,
}

// sequence reads the expressions and statements under n from child i on, and
// returns the chain of the first.
func (w *walker) sequence(n *sitter.Node, i uint, c code) (string, error) {
	first, read := "", false
	for i < n.NamedChildCount() {
		v, err := w.head(n.NamedChild(i), c)
		if err != nil {
			return "", err
		}
		for i++; i < n.NamedChildCount() && selectors[n.NamedChild(i).Kind()]; i++ {
			if v, err = w.follow(v, n.NamedChild(i), c); err != nil {
				return "", err
			}
		}
		if err := w.read(v, c); err != nil {
			return "", err
		}
		if !read {
			first, read = v.chain, true
		}
	}
	return first, nil
}

// head reads the start of an expression, or a whole statement.
func (w *walker) head(n *sitter.Node, c code) (value, error) {
	kind := n.Kind()
	if notCode[kind] {
		return value{}, nil
	}
	if opensScope[kind] {
		c = c.inner()
	}
	switch kind {
	case "identifier", "identifier_dollar_escaped":
		return w.name(n, c), nil
	case "this", "super":
		return value{chain: kind}, nil
	case "redirection", "initializer_list_entry":
		return value{}, w.handOver(n, c)
	case "new_expression", "const_object_expression":
		return w.construct(n, c)
	case "function_expression", "lambda_expression":
		return value{}, w.closure(n, c)
	case "constant_pattern":
		if q := firstOf(n, "qualified"); q != nil { // `case Status.paid:`
			return value{named: w.text(firstOf(q, "type_identifier")), at: q}, nil
		}
	case "initialized_variable_definition", "initialized_identifier", "for_loop_parts", "catch_clause", "variable_pattern", "pattern_variable_declaration":
		return value{}, w.bind(n, c)
	}
	chain, err := w.sequence(n, 0, c)
	return value{chain: w.outcome(n, chain)}, err
}

// outcome is the chain of what n makes of an expression with the chain given.
func (w *walker) outcome(n *sitter.Node, chain string) string {
	switch n.Kind() {
	case "parenthesized_expression", "if_null_expression", "argument", "expression_statement":
		return chain
	case "await_expression":
		return step(chain, Await)
	case "unary_expression":
		if firstOf(n, "await_expression") != nil { // not `!done`
			return chain
		}
	case "type_cast_expression":
		return typed(firstType(w.types(namedChildren(firstOf(n, "type_cast")))))
	}
	return ""
}

// name reads a bare name: a local, an import's prefix, or something of the
// class or file.
func (w *walker) name(n *sitter.Node, c code) value {
	name := w.text(n)
	if chain, local := c.locals[name]; local {
		return value{chain: chain}
	}
	if w.prefixes[name] {
		return value{chain: name, prefix: name}
	}
	return value{chain: name, named: name, at: n}
}

// follow goes on from v through one selector.
func (w *walker) follow(v value, sel *sitter.Node, c code) (value, error) {
	switch sel.Kind() {
	case "argument_part", "arguments":
		return w.called(v, sel, c)
	case "cascade_section":
		if err := w.read(v, c); err != nil {
			return value{}, err
		}
		_, err := w.cascade(value{chain: v.chain}, sel, c)
		return value{chain: v.chain}, err
	case "index_selector":
		if err := w.read(v, c); err != nil {
			return value{}, err
		}
		_, err := w.sequence(sel, 0, c)
		return value{chain: step(v.chain, Element)}, err
	}
	for _, part := range namedChildren(sel) {
		if part.Kind() != "identifier" {
			var err error
			if selectors[part.Kind()] {
				v, err = w.follow(v, part, c)
			}
			if err != nil {
				return value{}, err
			}
			continue
		}
		if v.prefix != "" { // `o.Order`
			name := v.prefix + "." + w.text(part)
			v = value{chain: name, named: name, at: part}
			continue
		}
		if err := w.read(v, c); err != nil {
			return value{}, err
		}
		v = value{chain: step(v.chain, w.text(part)), named: w.text(part), receiver: v.chain, member: true, at: part}
	}
	return v, nil
}

// called reads the call of v, its arguments, and what it gives. One type
// argument may say that: `getIt.get<Cart>()`.
func (w *walker) called(v value, sel *sitter.Node, c code) (value, error) {
	if err := w.call(v, c); err != nil {
		return value{}, err
	}
	c.passedTo = v
	_, err := w.sequence(sel, 0, c)
	given := w.types(namedChildren(firstOf(sel, "type_arguments")))
	switch {
	case len(given) != 1 || given[0] == "":
	case v.chain == "":
		return value{chain: typed(given[0])}, err
	case v.named != "":
		return value{chain: v.chain + "<" + given[0] + ">"}, err
	}
	return value{chain: v.chain}, err
}

// cascade reads one `..name(args)` or `..name = value` on v.
func (w *walker) cascade(v value, section *sitter.Node, c code) (value, error) {
	for i := uint(0); i < section.NamedChildCount(); i++ {
		part := section.NamedChild(i)
		if !selectors[part.Kind()] {
			if err := w.read(v, c); err != nil {
				return value{}, err
			}
			_, err := w.sequence(section, i, c) // what is assigned
			return value{}, err
		}
		var err error
		if v, err = w.follow(v, part, c); err != nil {
			return value{}, err
		}
	}
	return value{}, w.read(v, c)
}

// call emits the call of the name v ends in. A receiver of unknown type
// follows decision 0003: the bare name below blast's floor, or nothing for a
// common one.
func (w *walker) call(v value, c code) error {
	if v.named == "" {
		return nil
	}
	e := extract.EmittedEdge{SourceQualified: c.src, TargetQualified: v.named, FieldChain: v.receiver, Kind: model.EdgeCalls}
	if v.member && v.receiver == "" {
		conf, ok := extract.BareNameEdge(v.named, commonNames)
		if !ok {
			return nil
		}
		e.Confidence = conf
	}
	return w.edge(v.at, e)
}

// read emits the use of the name v ends in, when nothing called it: a getter,
// a class, or a method handed on as `onTap: pay`. The resolver drops one that
// is a field.
func (w *walker) read(v value, c code) error {
	if v.named == "" || v.member && v.receiver == "" {
		return nil
	}
	return w.edge(v.at, extract.EmittedEdge{
		SourceQualified: c.src, TargetQualified: v.named, FieldChain: v.receiver, Kind: model.EdgeReferences,
	})
}

// construct reads `new Order.empty()` and `const Order()`.
func (w *walker) construct(n *sitter.Node, c code) (value, error) {
	t := firstType(w.types(namedChildren(n)))
	v := value{chain: typed(t), named: typeName(t), at: n}
	if name := firstOf(n, "identifier"); name != nil {
		v.named, v.receiver, v.member = w.text(name), v.chain, true
	}
	if err := w.call(v, c); err != nil {
		return value{}, err
	}
	_, err := w.sequence(n, 0, code{src: c.src, locals: hidden(c.locals, v.named)})
	return value{chain: typed(t)}, err
}

// handOver reads what a constructor runs before its body: `this.of(id)` or
// `super(id)`, else a field it sets.
func (w *walker) handOver(n *sitter.Node, c code) error {
	children := namedChildren(n)
	if to := children[0].Kind(); to == "this" || to == "super" {
		v := value{at: n}
		if name := firstOf(n, "identifier"); name != nil {
			v = value{named: w.text(name), receiver: to, member: true, at: n}
		} else if to == "this" {
			v.named, _, _ = strings.Cut(c.src, ".")
		}
		if err := w.call(v, c); err != nil {
			return err
		}
		n = children[len(children)-1]
	}
	_, err := w.sequence(n, 0, c)
	return err
}

// hidden returns l with name bound to nothing known, so that reading it again
// says nothing.
func hidden(l locals, name string) locals {
	out := maps.Clone(l)
	out[name] = ""
	return out
}

// closure reads a function written in another: what it runs, its owner runs.
func (w *walker) closure(n *sitter.Node, c code) error {
	sig := n.ChildByFieldName("parameters")
	if sig != nil && sig.Kind() != "formal_parameter_list" { // `void show() { ... }` inside a method
		c.locals[w.memberName(sig)] = ""
	}
	inner := code{src: c.src, locals: c.locals}
	if sig != nil {
		inner.locals = w.parameters(sig, c.locals)
		if handed := givenToClosure[c.passedTo.named]; handed != "" {
			w.typeParametersBy(sig, step(c.passedTo.receiver, handed), inner.locals)
		}
	}
	body := n.ChildByFieldName("body")
	if body == nil {
		return nil
	}
	_, err := w.sequence(body, 0, inner)
	return err
}

// givenToClosure says what the core library's methods call a closure with: an
// element of the collection or stream, or what the future gives.
var givenToClosure = map[string]string{
	"any": Element, "every": Element, "expand": Element, "firstWhere": Element, "forEach": Element,
	"indexWhere": Element, "lastWhere": Element, "listen": Element, "map": Element, "removeWhere": Element,
	"retainWhere": Element, "singleWhere": Element, "sort": Element, "takeWhile": Element, "where": Element,
	"then": Await,
}

// typeParametersBy gives the parameters written without a type a chain.
func (w *walker) typeParametersBy(sig *sitter.Node, chain string, l locals) {
	for _, p := range namedChildren(sig) {
		if id := firstOf(p, "identifier"); id != nil && l[w.text(id)] == "" {
			l[w.text(id)] = chain
		}
	}
}

// defaults reads the values the parameters under n have when none is given:
// `{Rate rate = const Rate.zero()}`.
func (w *walker) defaults(sig *sitter.Node, c code) error {
	params := firstOf(sig, "formal_parameter_list")
	for _, optional := range namedChildren(params) {
		if optional.Kind() != "optional_formal_parameters" {
			continue
		}
		if _, err := w.sequence(optional, 0, c); err != nil {
			return err
		}
	}
	return nil
}

// parameters returns a copy of l with the parameters under n laid over it.
func (w *walker) parameters(n *sitter.Node, l locals) locals {
	out := maps.Clone(l)
	if out == nil {
		out = locals{}
	}
	_ = extract.WalkNamedDescendants(n, "formal_parameter", func(p *sitter.Node) error {
		name := p.ChildByFieldName("name")
		if name == nil {
			name = firstOf(p, "identifier")
		}
		for kind, root := range map[string]string{"constructor_param": "this", "super_formal_parameter": "super"} {
			if own := firstOf(p, kind); own != nil { // `this.pay`
				id := w.text(firstOf(own, "identifier"))
				out[id] = step(root, id)
			}
		}
		if name != nil && !isInType(p) {
			out[w.text(name)] = typed(firstType(w.types(namedChildren(p))))
		}
		return nil
	})
	return out
}

// isInType reports whether a parameter is one of a parameter's own type:
// `int a` in `void each(void visit(int a))`.
func isInType(p *sitter.Node) bool {
	for up := p.Parent(); up != nil && strings.Contains(up.Kind(), "parameter"); up = up.Parent() {
		if up.Kind() == "formal_parameter" {
			return true
		}
	}
	return false
}

// bind reads a declaration inside a body and records the names it binds.
func (w *walker) bind(n *sitter.Node, c code) error {
	written := typed(firstType(w.types(namedChildren(n))))
	switch n.Kind() {
	case "for_loop_parts":
		name := n.ChildByFieldName("name")
		if name == nil {
			_, err := w.sequence(n, 0, c)
			return err
		}
		chain, err := w.sequence(n, after(n, name), c)
		if written == "" {
			written = step(chain, Element)
		}
		c.locals[w.text(name)] = written
		return err
	case "catch_clause":
		typ := ""
		if before := n.PrevNamedSibling(); before != nil && before.Kind() != "block" { // `on StateError catch (e, stack)`
			typ = typed(firstType(w.types([]*sitter.Node{before})))
		}
		return extract.WalkNamedDescendants(n, "identifier", func(id *sitter.Node) error {
			c.locals[w.text(id)] = typ
			typ = ""
			return nil
		})
	case "variable_pattern":
		c.locals[w.text(firstOf(n, "identifier"))] = written
		return nil
	case "pattern_variable_declaration": // `final (a, b) = pair();`
		for i, part := range namedChildren(n) {
			if strings.HasSuffix(part.Kind(), "_pattern") {
				_ = extract.WalkNamedDescendants(part, "identifier", func(id *sitter.Node) error {
					c.locals[w.text(id)] = ""
					return nil
				})
				_, err := w.sequence(n, uint(i)+1, c)
				return err
			}
		}
		return nil
	}
	name := n.ChildByFieldName("name")
	if name == nil {
		name = firstOf(n, "identifier")
	}
	if name == nil {
		return nil
	}
	chain, err := w.sequence(n, after(n, name), c)
	if written == "" {
		written = chain
	}
	c.locals[w.text(name)] = written
	return err
}

// after is the index of the named child that follows child, or the end.
func after(n, child *sitter.Node) uint {
	if child == nil {
		return n.NamedChildCount()
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		if n.NamedChild(i).Equals(*child) {
			return i + 1
		}
	}
	return n.NamedChildCount()
}
