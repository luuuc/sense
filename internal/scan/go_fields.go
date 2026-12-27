package scan

import (
	"path"
	"path/filepath"
	"slices"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/resolve"
)

// go_fields.go keeps the type of every Go struct field, so that the resolver
// can type a call through one (resolve/go_fields.go). They are stored per file
// (file_table.go), as Java's members are: a composes link has no field name, and
// two fields of one type share a link.

const goFieldsMetaKey = "go_fields"

// syncGoFields records the fields of the files this scan read, and returns them
// with what is stored of the others, by type. A field the files of one package
// declare with two types, as per-platform files can, has none.
func (h *harness) syncGoFields() map[resolve.GoType]map[string]resolve.GoFieldType {
	files := h.filePaths("go")
	if len(files) == 0 {
		return nil
	}
	out := map[resolve.GoType]map[string]resolve.GoFieldType{}
	for file, fields := range syncFileTable(h, goFieldsMetaKey, files, h.goFields) {
		dir := path.Dir(filepath.ToSlash(file))
		for _, f := range fields {
			owner := resolve.GoType{Dir: dir, Name: f.Struct}
			typ := resolve.GoFieldType{Name: f.Type, ImportPath: f.ImportPath, Embedded: f.Embedded}
			if out[owner] == nil {
				out[owner] = map[string]resolve.GoFieldType{}
			}
			if prev, seen := out[owner][f.Name]; seen && prev != typ {
				typ = resolve.GoFieldType{}
			}
			out[owner][f.Name] = typ
		}
	}
	return out
}

// addChangedGoFields adds the fields of the changed files whose type is another
// than before. A call goes through them by name, from files that may not name
// the struct.
func (h *harness) addChangedGoFields(c *changedSet, changed []*fileResult, gone []string) {
	h.goFieldsBefore, _ = readFileTable[extract.GoField](h, goFieldsMetaKey)
	mark := func(old, now []extract.GoField) {
		for _, f := range old {
			if !slices.Contains(now, f) {
				c.names.add(f.Name)
				if f.Embedded {
					c.types[f.Struct] = true
				}
			}
		}
	}
	for _, fr := range changed {
		before := h.goFieldsBefore[fr.Rel]
		mark(before, fr.GoFields)
		mark(fr.GoFields, before)
	}
	for _, rel := range gone {
		mark(h.goFieldsBefore[rel], nil)
	}
}

// addGoFieldsOf adds the fields that hold one of the changed types, and the
// types that embed one, with their own fields. A chain that goes on from the
// type passes through one of them, and may name nothing else of what changed.
func (h *harness) addGoFieldsOf(c *changedSet) {
	names := map[string]bool{}
	for t := range c.types {
		names[lastWord(t)] = true
	}
	var fields []extract.GoField
	for _, byPath := range []map[string][]extract.GoField{h.goFieldsBefore, h.goFields} {
		for _, of := range byPath {
			fields = append(fields, of...)
		}
	}
	for grew := true; grew; {
		grew = false
		for _, f := range fields {
			if !names[f.Type] {
				continue
			}
			c.names.add(f.Name)
			if f.Embedded && !names[f.Struct] {
				names[f.Struct], grew = true, true
			}
		}
	}
}
