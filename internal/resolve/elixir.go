package resolve

import (
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// elixir.go binds the edges of Elixir files and of their templates. An Elixir
// call names its module in full or not at all, so nothing is bound by its last
// word. An edge can lead to several functions: one per module a config key
// names, one per implementation of what a protocol asks for.

// elixirIndex is what the Elixir files of the repo say of their modules.
type elixirIndex struct {
	modules map[string]extract.ElixirModule
	// file is the path of the file that declares each module.
	file map[string]string
	// config lists the modules config files name under a key.
	config map[string][]string
	// implementers lists the modules that implement a protocol or a behaviour.
	implementers map[string][]string
	// owners maps a folder of templates, or the path of a module's file
	// without its extension, to the module whose functions they are.
	owners map[string]string
}

// WithElixir attaches what each Elixir file declares, by path, and returns the
// Index for chaining.
func (ix *Index) WithElixir(files map[string]extract.ElixirFile) *Index {
	e := &elixirIndex{
		modules: map[string]extract.ElixirModule{}, file: map[string]string{}, config: map[string][]string{},
		implementers: map[string][]string{}, owners: map[string]string{},
	}
	for _, p := range slices.Sorted(maps.Keys(files)) {
		for _, c := range files[p].Config {
			if !slices.Contains(e.config[c.Key], c.Module) {
				e.config[c.Key] = append(e.config[c.Key], c.Module)
			}
		}
		for _, m := range files[p].Modules {
			e.modules[m.Name], e.file[m.Name] = m, p
			for _, dir := range m.Templates {
				e.owners[dir] = m.Name
			}
			if _, taken := e.owners[withoutExtension(p)]; !taken {
				e.owners[withoutExtension(p)] = m.Name
			}
			for _, asked := range m.Implements {
				e.implementers[asked] = append(e.implementers[asked], m.Name)
			}
		}
	}
	ix.elixir = e
	return ix
}

func withoutExtension(p string) string { return strings.TrimSuffix(p, path.Ext(p)) }

func isElixirLanguage(lang string) bool { return lang == "elixir" || lang == "eex" }

// elixirTargets returns every symbol an edge of an Elixir file or template
// leads to. ok is false for a file of another language.
func (ix *Index) elixirTargets(req Request) (refs []model.SymbolRef, ok bool) {
	if !isElixirLanguage(ix.fileLang[req.SourceFileID]) {
		return nil, false
	}
	if ix.elixir == nil {
		return nil, true
	}
	around, written := ix.elixirAround(req)
	switch prefix, rest := elixirPrefix(req.Target); {
	case prefix == extract.PrefixElixirConfig:
		refs = elixirEach(ix.elixir.config, rest, ix.elixirFunction)
	case prefix == extract.PrefixElixirImpl:
		refs = elixirEach(ix.elixir.implementers, rest, func(module, name string) []model.SymbolRef {
			return ix.elixirSymbols(module + "." + name)
		})
	case prefix == extract.PrefixPhoenixTemplate:
		view, file, _ := strings.Cut(rest, "/")
		refs = ix.elixirRendered(around, written(view), file)
	case req.Kind != model.EdgeCalls:
		refs = ix.elixirSymbols(req.Target)
	case strings.Contains(req.Target, "."):
		dot := strings.LastIndex(req.Target, ".")
		refs = ix.elixirFunction(written(req.Target[:dot]), req.Target[dot+1:])
	default:
		refs = elixirFirst(around, func(module string) []model.SymbolRef { return ix.elixirFunction(module, req.Target) })
	}
	return filterByTestDirection(refs, ix.fileIsTest[req.SourceFileID], ix.fileIsTest), true
}

// elixirPrefix splits a target the extractor marked into its prefix and the
// rest. prefix is "" for a plain name.
func elixirPrefix(target string) (prefix, rest string) {
	for _, p := range []string{extract.PrefixElixirConfig, extract.PrefixElixirImpl, extract.PrefixPhoenixTemplate} {
		if rest, ok := strings.CutPrefix(target, p); ok {
			return p, rest
		}
	}
	return "", target
}

// elixirEach reads "key#name" and returns what find gives for name in each
// module the table lists under key.
func elixirEach(table map[string][]string, target string, find func(module, name string) []model.SymbolRef) []model.SymbolRef {
	key, name, _ := strings.Cut(target, "#")
	var refs []model.SymbolRef
	for _, module := range table[key] {
		refs = append(refs, find(module, name)...)
	}
	return refs
}

// elixirFirst returns what find gives for the module, or else for the first
// module it imports that has any: a bare name is the module's own before it is
// an imported one.
func elixirFirst(m extract.ElixirModule, find func(module string) []model.SymbolRef) []model.SymbolRef {
	if refs := find(m.Name); len(refs) > 0 {
		return refs
	}
	for _, imported := range m.Imports {
		if refs := find(imported); len(refs) > 0 {
			return refs
		}
	}
	return nil
}

// elixirRendered returns the template files a render names. A module that
// imports a view renders with it: `render("show.html")` there is the view's.
func (ix *Index) elixirRendered(around extract.ElixirModule, view, file string) []model.SymbolRef {
	if view != around.Name {
		return ix.elixirTemplates(view, file)
	}
	return elixirFirst(around, func(module string) []model.SymbolRef { return ix.elixirTemplates(module, file) })
}

// elixirAround returns the module an edge is read in, and how to read a
// module name it writes. Code names the module around it and has its aliases
// put in full already. A template is read with the names of the module that
// owns it: the one that has its folder, or the file beside it.
func (ix *Index) elixirAround(req Request) (extract.ElixirModule, func(string) string) {
	e := ix.elixir
	file, isTemplate := strings.CutPrefix(req.SourceQualified, extract.PrefixPhoenixTemplate)
	if isTemplate {
		owner, ok := e.owners[path.Dir(file)]
		if !ok {
			owner = e.owners[withoutExtension(file)]
		}
		m := e.modules[owner]
		return m, func(written string) string {
			if written == "" {
				return m.Name
			}
			return m.Expand(written)
		}
	}
	asWritten := func(written string) string { return written }
	if m, ok := e.modules[req.SourceQualified]; ok {
		return m, asWritten
	}
	return e.modules[trimLastSegment(req.SourceQualified, ".")], asWritten
}

// elixirSymbols returns the Elixir symbols of a name.
func (ix *Index) elixirSymbols(qualified string) []model.SymbolRef {
	var out []model.SymbolRef
	for _, r := range ix.byQualified[qualified] {
		if isElixirLanguage(r.Language) {
			out = append(out, r)
		}
	}
	return out
}

// elixirFunction returns what a call of module.name runs: the function, or
// the template that stands for it.
func (ix *Index) elixirFunction(module, name string) []model.SymbolRef {
	refs := ix.elixirSymbols(module + "." + name)
	if len(refs) == 0 {
		refs = ix.elixirTemplates(module, name+".html")
		if name == "render" {
			refs = append(refs, ix.elixirSymbols(extract.PrefixPhoenixTemplate+withoutExtension(ix.elixir.file[module])+".html")...)
		}
		return refs
	}
	return refs
}

// elixirTemplates returns the template files of a name in the folders a
// module owns.
func (ix *Index) elixirTemplates(module, file string) []model.SymbolRef {
	var out []model.SymbolRef
	for _, dir := range ix.elixir.modules[module].Templates {
		out = append(out, ix.elixirSymbols(extract.PrefixPhoenixTemplate+dir+"/"+file)...)
	}
	return out
}
