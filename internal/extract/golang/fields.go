package golang

// fields.go streams what each struct field is declared as, and writes the
// receiver of `h.store.Save()` as the chain it walks: OrderHandler, then store.
// The type of store is often declared in another file, so the resolver walks
// the chain (resolve/go_fields.go).

import (
	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// emitFields streams the named fields of a struct, and what it embeds. A field
// that holds no one named type (a slice, a map, a func) has nothing to call.
func (w *walker) emitFields(structNode *sitter.Node, owner string, typeParams map[string]bool) error {
	list := structNode.NamedChild(0)
	for i := uint(0); list != nil && i < list.NamedChildCount(); i++ {
		decl := list.NamedChild(i)
		if decl == nil || decl.Kind() != "field_declaration" {
			continue
		}
		var names []string
		for j := uint(0); j < decl.NamedChildCount(); j++ {
			if c := decl.NamedChild(j); c.Kind() == "field_identifier" {
				names = append(names, extract.Text(c, w.source))
			}
		}
		if err := w.emitField(owner, names, decl.ChildByFieldName("type"), typeParams); err != nil {
			return err
		}
	}
	return nil
}

// emitField streams one declaration. Without names, it embeds the type: its
// fields and methods are the owner's too.
func (w *walker) emitField(owner string, names []string, typeNode *sitter.Node, typeParams map[string]bool) error {
	fe, ok := w.emit.(extract.GoHarvestEmitter)
	if !ok {
		return nil
	}
	tr := unwrapTypeName(typeNode, w.source)
	path, imported := w.imports[tr.qualifier]
	if tr.name == "" || tr.qualifier != "" && !imported ||
		tr.qualifier == "" && (goPredeclaredTypes[tr.name] || typeParams[tr.name]) {
		return nil
	}
	field := extract.GoField{Struct: owner, Type: tr.name, ImportPath: path}
	if len(names) == 0 {
		field.Name, field.Embedded = tr.name, true
		return fe.GoField(field)
	}
	for _, name := range names {
		field.Name = name
		if err := fe.GoField(field); err != nil {
			return err
		}
	}
	return nil
}

// fieldChain writes the receiver of a call on a field: "OrderHandler.store" for
// h.store, with the import path of the first type if another package has it. It
// gives "" when the first name is not a variable of a known type.
func (w *walker) fieldChain(operand *sitter.Node, types map[string]localType) (chain, importPath string) {
	var fields []string
	for operand != nil && operand.Kind() == "selector_expression" {
		fields = append(fields, extract.Text(operand.ChildByFieldName("field"), w.source))
		operand = operand.ChildByFieldName("operand")
	}
	if operand == nil || operand.Kind() != "identifier" {
		return "", ""
	}
	root := types[extract.Text(operand, w.source)]
	if root.name == "" {
		return "", ""
	}
	chain = root.name
	for i := len(fields) - 1; i >= 0; i-- {
		chain += "." + fields[i]
	}
	return chain, root.importPath
}
