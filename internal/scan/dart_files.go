package scan

import (
	"iter"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/resolve"
	"github.com/luuuc/sense/internal/sqlite"
)

// dart_files.go keeps what every Dart file declares, imports and exports, so
// that the resolver can follow a call through files this scan did not read
// (resolve/dart.go).

const dartFilesMetaKey = "dart_files"

// syncDartFiles records what the Dart files of this scan declare and returns
// that of every file. An update that reads no Dart needs it too: it can
// link untouched files again.
func (h *harness) syncDartFiles() map[string][]extract.DartFile {
	files := h.filePaths("dart")
	if len(files) == 0 {
		return nil
	}
	h.dartIDs = files
	return syncFileTable(h, dartFilesMetaKey, files, h.dartFiles)
}

func (h *harness) attachDart(resolver *resolve.Index, stored map[string][]extract.DartFile) {
	if len(stored) == 0 {
		return
	}
	files := make(map[string]extract.DartFile, len(stored))
	for p, f := range stored {
		files[p] = f[0]
	}
	resolver.WithDart(files, h.dartIDs, h.dartPackages())
}

var pubspecName = regexp.MustCompile(`(?m)^name:\s*['"]?(\w+)`)

// dartPackages maps the name of each package in the repo to its lib folder,
// from the pubspec.yaml above any Dart file. An app may generate its pubspec
// and leave it out of the repo: a lib folder that is the only one without is ""
// here.
func (h *harness) dartPackages() map[string]string {
	packages, read := map[string]string{}, map[string]bool{}
	named, libs := map[string]bool{}, map[string]bool{}
	for p := range h.dartIDs {
		if dir, _, ok := strings.Cut("/"+p, "/lib/"); ok {
			libs[path.Join(strings.TrimPrefix(dir, "/"), "lib")] = true
		}
		for dir := path.Dir(p); !read[dir]; dir = path.Dir(dir) {
			read[dir] = true
			spec, err := os.ReadFile(filepath.Join(h.root, filepath.FromSlash(dir), "pubspec.yaml"))
			if m := pubspecName.FindSubmatch(spec); err == nil && m != nil {
				lib := path.Join(dir, "lib")
				named[lib] = true
				if packages[string(m[1])] == "" || lib < packages[string(m[1])] {
					packages[string(m[1])] = lib
				}
			}
		}
	}
	maps.DeleteFunc(libs, func(lib string, _ bool) bool { return named[lib] })
	if len(libs) == 1 {
		for lib := range libs {
			packages[""] = lib
		}
	}
	return packages
}

// addChangedDart adds the names that lead elsewhere because of what the changed
// files declare: a member or variable whose type is another than before, and
// every one typed through it. It returns the ids of files to link again
// whatever they name, as the update changes which names they see.
func (h *harness) addChangedDart(c *changedSet, changed []*fileResult, gone []string, known map[string]sqlite.CachedFile) map[int64]bool {
	before, _ := readFileTable[extract.DartFile](h, dartFilesMetaKey)
	now := maps.Clone(before)
	for _, rel := range gone {
		delete(now, rel)
	}
	for _, fr := range changed {
		if fr.DartFile != nil {
			now[fr.Rel] = []extract.DartFile{*fr.DartFile}
		}
	}
	names, relink := newNameSet(), map[int64]bool{}
	for rel := range mergedKeys(before, now) {
		was, is := dartFileOf(before, rel), dartFileOf(now, rel)
		addDartDifferences(names, was, is)
		addDartDifferences(names, is, was)
		for _, other := range seesThrough(rel, was, is, before) {
			relink[known[other].ID] = true
		}
	}
	for size := -1; len(names.exact) > max(size, 0); {
		size = len(names.exact)
		addDartTypedBy(names, before)
		addDartTypedBy(names, now)
	}
	for name := range names.exact {
		c.names.add(name)
	}
	return relink
}

// seesThrough lists the files that see other names once what rel imports,
// exports or belongs to changes: its parts, or maybe any file.
func seesThrough(rel string, was, is extract.DartFile, all map[string][]extract.DartFile) []string {
	sameImports := slices.Equal(was.Imports, is.Imports)
	if !slices.Equal(was.Exports, is.Exports) || !slices.Equal(was.Parts, is.Parts) || was.PartOf != is.PartOf ||
		is.PartOf != "" && !sameImports {
		return slices.Collect(maps.Keys(all))
	}
	var parts []string
	if !sameImports {
		for _, part := range is.Parts {
			parts = append(parts, path.Join(path.Dir(rel), part))
		}
	}
	return parts
}

func mergedKeys[V any](a, b map[string]V) iter.Seq[string] {
	merged := maps.Clone(a)
	maps.Copy(merged, b)
	return maps.Keys(merged)
}

func dartFileOf(files map[string][]extract.DartFile, rel string) extract.DartFile {
	if f := files[rel]; len(f) > 0 {
		return f[0]
	}
	return extract.DartFile{}
}

// addDartDifferences adds what a declares and b does not, or not the same way.
func addDartDifferences(names nameSet, a, b extract.DartFile) {
	addChains(names, a.Vars, b.Vars)
	for _, t := range a.Types {
		i := slices.IndexFunc(b.Types, func(o extract.DartType) bool { return o.Name == t.Name && o.Extension == t.Extension })
		var other extract.DartType
		if i >= 0 {
			other = b.Types[i]
		}
		addChains(names, t.Members, other.Members)
		t.Members, other.Members = nil, nil
		if !reflect.DeepEqual(t, other) {
			names.add(t.Name)
		}
	}
}

func addChains(names nameSet, a, b map[string]string) {
	for name, chain := range a {
		if other, ok := b[name]; !ok || other != chain {
			names.add(name)
		}
	}
}

// addDartTypedBy adds the members and variables whose chain goes through one of
// names, and the types made from one.
func addDartTypedBy(names nameSet, files map[string][]extract.DartFile) {
	add := func(chains map[string]string) {
		for name, chain := range chains {
			if !names.exact[name] && names.holdsWordOf(chain) {
				names.add(name)
			}
		}
	}
	for rel := range files {
		f := dartFileOf(files, rel)
		add(f.Vars)
		for _, t := range f.Types {
			add(t.Members)
			if made := strings.Join(slices.Concat(t.Supers, t.Interfaces, t.Params, []string{t.Alias}), " "); names.holdsWordOf(made) {
				names.add(t.Name)
			}
		}
	}
}
