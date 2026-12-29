package swift

import (
	"regexp"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// HarvestsMentions reports that every Swift file streams the names it writes,
// so the dead-code gate can prove a name written nowhere.
func (Extractor) HarvestsMentions() bool { return true }

// harvest streams what the dead-code voice reads: every name the file writes
// other than to declare it, and what runs without being named.
func (w *walker) harvest(root *sitter.Node) error {
	// One read of the tree serves every pass below, each about one kind of node.
	nodes := extract.IndexNamed(root)
	if me, ok := w.emit.(extract.MentionEmitter); ok {
		if err := w.harvestMentions(root, nodes, me); err != nil {
			return err
		}
	}
	he, ok := w.emit.(extract.SwiftHarvestEmitter)
	if !ok {
		return nil
	}
	for _, kind := range []string{"class_declaration", "protocol_declaration"} {
		err := nodes.Walk(kind, func(n *sitter.Node) error { return w.harvestType(n, he) })
		if err != nil {
			return err
		}
	}
	for _, kind := range []string{"function_declaration", "property_declaration"} {
		err := nodes.Walk(kind, func(n *sitter.Node) error { return w.harvestMember(n, he) })
		if err != nil {
			return err
		}
	}
	return nil
}

// MentionsInText lists every word of a file that is not indexed.
func (Extractor) MentionsInText(source []byte) []string {
	return wordsInText.FindAllString(string(source), -1)
}

var wordsInText = regexp.MustCompile(`[\p{L}_][\p{L}\p{N}_]*`)

// harvestMentions streams the names the file writes. A file with parse errors
// streams every word, its own declarations included: what the parser made of
// it proves nothing.
func (w *walker) harvestMentions(root *sitter.Node, nodes *extract.NodeIndex, me extract.MentionEmitter) error {
	names := w.namesWritten(nodes)
	if root.HasError() {
		names = Extractor{}.MentionsInText(w.source)
	}
	for _, n := range names {
		if err := me.MentionName(n); err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) namesWritten(nodes *extract.NodeIndex) []string {
	name := func(n *sitter.Node, _ []byte) string { return w.name(n) }
	names := extract.HarvestMentionsIn(nodes, w.source, extract.MentionWalkSpec{
		NameOf:             map[string]func(*sitter.Node, []byte) string{"simple_identifier": name, "type_identifier": name},
		SkipDefinitionName: w.isDefinitionName,
	})
	_ = nodes.Walk("line_str_text", func(n *sitter.Node) error {
		if s := w.text(n); namesInString.MatchString(s) {
			names = append(names, strings.Split(s, ".")...)
		}
		return nil
	})
	return names
}

// namesInString matches a string that may name code: NSClassFromString takes
// "Shop.CartController".
var namesInString = regexp.MustCompile(`^[A-Za-z_]\w*(\.[A-Za-z_]\w*)*$`)

// isDefinitionName reports whether n is the name a declaration gives its
// symbol. The type an extension extends counts as one: extending a type does
// not use it.
func (w *walker) isDefinitionName(n *sitter.Node) bool {
	p := n.Parent()
	if p == nil {
		return false
	}
	switch p.Kind() {
	case "function_declaration", "protocol_function_declaration", "class_declaration",
		"protocol_declaration", "typealias_declaration":
		return isField(p, "name", n)
	case "user_type":
		ext := p.Parent()
		return ext != nil && ext.Kind() == "class_declaration" && isField(ext, "name", p) && n.NextNamedSibling() == nil
	case "pattern":
		decl := p.Parent()
		if decl == nil || !isField(decl, "name", p) {
			return false
		}
		return decl.Kind() == "protocol_property_declaration" || decl.Kind() == "property_declaration" && !w.isStored(decl)
	}
	return false
}

func isField(parent *sitter.Node, field string, n *sitter.Node) bool {
	f := parent.ChildByFieldName(field)
	return f != nil && f.Equals(*n)
}

// harvestType streams a type that code outside the repo may find or call into:
// by a base whose reach is not known, or by an attribute. An extension may be
// the one to say so.
func (w *walker) harvestType(n *sitter.Node, he extract.SwiftHarvestEmitter) error {
	name := w.typeName(n.ChildByFieldName("name"))
	if name == "" || !w.isOpen(n) {
		return nil
	}
	return he.SwiftOpenType(lastPart(name))
}

func (w *walker) isOpen(n *sitter.Node) bool {
	if w.hasRuntimeAttribute(n) {
		return true
	}
	for i := uint(0); i < n.NamedChildCount(); i++ {
		c := n.NamedChild(i)
		if c.Kind() != "inheritance_specifier" {
			continue
		}
		if _, known := model.SwiftKnownProtocols[lastPart(w.typeName(c.ChildByFieldName("inherits_from")))]; !known {
			return true
		}
	}
	return false
}

// harvestMember streams a member that runs without being named: an override,
// an attributed one (`@IBAction`, or any in an `@objc` extension), and a fileprivate one of an open type,
// which may still answer to the type's base where a private one cannot.
func (w *walker) harvestMember(n *sitter.Node, he extract.SwiftHarvestEmitter) error {
	name := w.propertyName(n)
	if n.Kind() == "function_declaration" {
		name = w.name(n.ChildByFieldName("name"))
	}
	if name == "" || !w.runsUnnamed(n) {
		return nil
	}
	return he.SwiftRuntimeName(name)
}

func (w *walker) runsUnnamed(n *sitter.Node) bool {
	t := enclosingType(n)
	if w.hasRuntimeAttribute(n) || t != nil && w.isExtension(t) && w.hasRuntimeAttribute(t) {
		return true
	}
	mods := childOfKind(n, "modifiers")
	if mods == nil {
		return false
	}
	for i := uint(0); i < mods.NamedChildCount(); i++ {
		switch w.text(mods.NamedChild(i)) {
		case "override":
			return true
		case "fileprivate":
			if t != nil && w.isOpen(t) {
				return true
			}
		}
	}
	return false
}

func (w *walker) isExtension(n *sitter.Node) bool {
	kind := n.ChildByFieldName("declaration_kind")
	return kind != nil && w.text(kind) == "extension"
}

func enclosingType(n *sitter.Node) *sitter.Node {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Kind() == "class_declaration" {
			return p
		}
	}
	return nil
}

// inertAttributes only inform the compiler. Any other attribute may hand the
// declaration to a runtime, a macro or a tool: `@objc`, `@IBAction`, `@main`,
// `@Test`, `@Model`.
var inertAttributes = map[string]bool{
	"ViewBuilder": true, "ToolbarContentBuilder": true, "SceneBuilder": true, "CommandsBuilder": true,
	"MainActor": true, "Observable": true, "available": true, "discardableResult": true, "Sendable": true,
	"inlinable": true, "inline": true, "usableFromInline": true, "frozen": true, "preconcurrency": true,
	"nonobjc": true, "unchecked": true, "concurrent": true,
}

func (w *walker) hasRuntimeAttribute(n *sitter.Node) bool {
	mods := childOfKind(n, "modifiers")
	if mods == nil {
		return false
	}
	for i := uint(0); i < mods.NamedChildCount(); i++ {
		a := mods.NamedChild(i)
		if a.Kind() == "attribute" && !inertAttributes[lastPart(w.typeName(childOfKind(a, "user_type")))] {
			return true
		}
	}
	return false
}

func lastPart(name string) string { return name[strings.LastIndex(name, ".")+1:] }
