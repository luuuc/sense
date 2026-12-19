package tsjs

import (
	"path"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// importpaths.go annotates edges with the file their target was imported from,
// so the resolver binds `PaymentsService` to the one in the imported file
// rather than picking among every same-named class in the repo (see
// resolve/typescript.go). It rides the Go lane's fields: TargetImportPath is
// the imported module (a relative one as a `./`-prefixed repo path without
// extension, a bare one such as `@nestjs/common` or a tsconfig alias as
// written) and TargetInPackage is the name inside it. TargetQualified is left
// as written, so anything the resolver cannot place degrades to the old lane.

// importBinding is one imported local name: the module it came from and the
// name it has there. namespace marks `import * as ns`, whose members are
// reached as `ns.member`.
type importBinding struct {
	module    string
	name      string
	namespace bool
}

// collectImports reads the file's top-level import statements into a table
// keyed by local name.
func (w *walker) collectImports(root *sitter.Node) map[string]importBinding {
	imports := map[string]importBinding{}
	for i := uint(0); i < root.NamedChildCount(); i++ {
		n := root.NamedChild(i)
		if n.Kind() != "import_statement" {
			continue
		}
		module := w.importModule(n.ChildByFieldName("source"))
		if module == "" {
			continue
		}
		for j := uint(0); j < n.NamedChildCount(); j++ {
			if clause := n.NamedChild(j); clause.Kind() == "import_clause" {
				w.collectClause(clause, module, imports)
			}
		}
	}
	return imports
}

// collectClause records the names one import clause binds: a default import,
// a namespace import, and each `{ A }` or `{ A as B }` specifier.
func (w *walker) collectClause(clause *sitter.Node, module string, imports map[string]importBinding) {
	for k := uint(0); k < clause.NamedChildCount(); k++ {
		c := clause.NamedChild(k)
		switch c.Kind() {
		case "identifier": // default import: assume the export carries the local name
			name := extract.Text(c, w.source)
			imports[name] = importBinding{module: module, name: name}
		case "namespace_import":
			if id := c.NamedChild(0); id != nil {
				imports[extract.Text(id, w.source)] = importBinding{module: module, namespace: true}
			}
		case "named_imports":
			for s := uint(0); s < c.NamedChildCount(); s++ {
				spec := c.NamedChild(s)
				name := extract.Text(spec.ChildByFieldName("name"), w.source)
				local := name
				if alias := spec.ChildByFieldName("alias"); alias != nil {
					local = extract.Text(alias, w.source)
				}
				imports[local] = importBinding{module: module, name: name}
			}
		}
	}
}

// importModule names the module an import statement reads: a relative
// specifier as a `./`-prefixed repo path, a bare one as written, or "" for one
// that climbs out of the repo.
func (w *walker) importModule(source *sitter.Node) string {
	if source == nil || source.NamedChildCount() == 0 {
		return ""
	}
	return w.moduleOf(extract.Text(source.NamedChild(0), w.source))
}

// moduleOf normalizes one import specifier: a relative one to a `./`-prefixed
// repo path, a bare one as written, "" for one that climbs out of the repo.
func (w *walker) moduleOf(spec string) string {
	if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
		return spec // bare: the resolver maps it through tsconfig and package.json
	}
	p := path.Join(path.Dir(w.filePath), spec)
	if p == ".." || strings.HasPrefix(p, "../") {
		return ""
	}
	return "./" + p
}

// importAnnotator wraps the file's emitter and stamps the import annotation on
// every edge whose target's first segment is an imported name.
type importAnnotator struct {
	extract.Emitter
	imports map[string]importBinding
}

func (a importAnnotator) Edge(e extract.EmittedEdge) error {
	if e.TargetImportPath != "" || e.Kind == model.EdgeImports {
		return a.Emitter.Edge(e) // re-export bookkeeping is annotated at its source
	}
	head, rest, dotted := strings.Cut(e.TargetQualified, ".")
	if b, ok := a.imports[head]; ok {
		switch {
		case b.namespace && dotted:
			e.TargetImportPath, e.TargetInPackage = b.module, rest
		case !b.namespace:
			e.TargetImportPath, e.TargetInPackage = b.module, b.name
			if dotted {
				e.TargetInPackage += "." + rest
			}
		}
	}
	return a.Emitter.Edge(e)
}
