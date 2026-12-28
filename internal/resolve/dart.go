package resolve

import (
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/extract/dart"
	"github.com/luuuc/sense/internal/model"
)

// dart.go looks a Dart name up the way the compiler does: among the members of
// the class around it and what the class is made from, then in its library (a
// file and its parts), then in what the library imports, with what that
// exports. A name found by none of these is not the repo's.
//
// It also follows the chains the extractor leaves on a receiver
// (extract/dart/code.go). `wallet.history.save()` in a class with a
// `WalletBase wallet` is a save of what WalletBase calls history. Its type may
// be one the class was given: `T history` in `WalletBase<T extends History>` is
// ElectrumHistory in a class that extends WalletBase<ElectrumHistory>.

type dartIndex struct {
	files map[int64]dartFile
	ids   map[string]int64 // by path
	// declared lists the files that declare a type or variable, by name.
	declared map[string][]int64
	// extensions are what extensions add to a type, by its name.
	extensions map[string][]dartClass
	visible    map[int64]map[int64]bool // filled as files are asked for
	symbols    map[dartName]model.SymbolRef
}

type dartFile struct {
	extract.DartFile
	path  string
	types map[string]extract.DartType
	// imports, exports are ids of files of the repo. library lists the files that
	// share this one's names, itself included.
	imports, exports, library []int64
	// prefixed are the imports read under a name.
	prefixed map[string][]int64
}

type dartName struct {
	qualified string
	file      int64
}

type dartClass struct {
	extract.DartType
	file int64
}

// dartType is a type with its arguments, each known from where it is written.
type dartType struct {
	class dartClass // zero for one the repo does not declare
	name  string
	args  []*dartType
}

// dartScope is where a chain or type is written: a file, the class around it,
// and what the class's parameters stand for.
type dartScope struct {
	file  int64
	class dartClass
	given map[string]*dartType
	depth int
}

// maxDartDepth bounds the chains a chain goes through: `final a = b.c` where c
// is itself read off something.
const maxDartDepth = 24

// WithDart attaches what each Dart file declares, by path, and the lib folder of
// each package of the repo, and returns the Index for chaining. The package ""
// is one whose name is not known: a package nothing else declares may be it.
func (ix *Index) WithDart(files map[string]extract.DartFile, ids map[string]int64, packages map[string]string) *Index {
	d := &dartIndex{
		files: map[int64]dartFile{}, ids: ids, declared: map[string][]int64{},
		extensions: map[string][]dartClass{}, visible: map[int64]map[int64]bool{}, symbols: map[dartName]model.SymbolRef{},
	}
	for _, p := range slices.Sorted(maps.Keys(files)) {
		d.add(p, files[p], packages)
	}
	d.joinLibraries(packages)
	for _, refs := range ix.byQualified {
		for _, r := range refs {
			if r.Language == "dart" {
				d.symbols[dartName{r.Qualified, r.FileID}] = r
			}
		}
	}
	ix.dart = d
	return ix
}

// IsDartFile reports whether a file is written in Dart.
func (ix *Index) IsDartFile(fileID int64) bool { return ix.fileLang[fileID] == "dart" }

func (d *dartIndex) add(p string, f extract.DartFile, packages map[string]string) {
	id := d.ids[p]
	file := dartFile{DartFile: f, path: p, types: map[string]extract.DartType{}, library: []int64{id}}
	for _, t := range f.Types {
		if t.Extension {
			d.extensions[t.Name] = append(d.extensions[t.Name], dartClass{t, id})
			continue
		}
		file.types[t.Name] = t
		d.declared[t.Name] = append(d.declared[t.Name], id)
	}
	for name := range f.Vars {
		d.declared[name] = append(d.declared[name], id)
	}
	file.prefixed = map[string][]int64{}
	for _, imported := range f.Imports {
		uri, prefix := dart.SplitImport(imported)
		found := d.targets(p, []string{uri}, packages)
		file.imports = append(file.imports, found...)
		if prefix != "" {
			file.prefixed[prefix] = append(file.prefixed[prefix], found...)
		}
	}
	file.exports = d.targets(p, f.Exports, packages)
	d.files[id] = file
}

// targets are the files of the repo that uris written in the file p name.
func (d *dartIndex) targets(p string, uris []string, packages map[string]string) []int64 {
	var out []int64
	for _, uri := range uris {
		target := path.Join(path.Dir(p), uri)
		if rest, ok := strings.CutPrefix(uri, "package:"); ok {
			name, file, _ := strings.Cut(rest, "/")
			lib, local := packages[name]
			if !local {
				if lib = packages[""]; lib == "" {
					continue
				}
			}
			target = path.Join(lib, file)
		}
		if id, ok := d.ids[target]; ok {
			out = append(out, id)
		}
	}
	return out
}

// joinLibraries gives a file and its parts one set of names and imports. Either
// side may be the one that says they belong together: a generated part is often
// not in the repo, and an old one names a library and not a file.
func (d *dartIndex) joinLibraries(packages map[string]string) {
	main := map[int64]int64{}
	for id, f := range d.files {
		for _, part := range d.targets(f.path, f.Parts, packages) {
			main[part] = id
		}
	}
	for id, f := range d.files {
		if of := d.targets(f.path, []string{f.PartOf}, packages); f.PartOf != "" && len(of) > 0 {
			main[id] = of[0]
		}
	}
	for part, of := range main {
		if f := d.files[of]; part != of {
			f.library = append(f.library, part)
			slices.Sort(f.library)
			d.files[of] = f
		}
	}
	for part, of := range main {
		f := d.files[part]
		f.library, f.imports, f.exports = d.files[of].library, d.files[of].imports, d.files[of].exports
		d.files[part] = f
	}
}

// sees lists the files whose public names a file can use without a word on
// where they are from.
func (d *dartIndex) sees(file int64) map[int64]bool {
	if seen, ok := d.visible[file]; ok {
		return seen
	}
	d.visible[file] = d.exported(d.files[file].imports)
	return d.visible[file]
}

// exported lists the files whose names an import of any of files brings.
func (d *dartIndex) exported(files []int64) map[int64]bool {
	seen := map[int64]bool{}
	next := slices.Clone(files)
	for len(next) > 0 {
		id := next[0]
		next = next[1:]
		if seen[id] {
			continue
		}
		for _, member := range d.files[id].library {
			seen[member] = true
		}
		seen[id] = true
		next = append(next, d.files[id].exports...)
	}
	return seen
}

// declaring returns the file whose declaration a name means where it is
// written, or false for one that is not the repo's.
func (d *dartIndex) declaring(name string, from int64) (int64, bool) {
	if prefix, name, ok := strings.Cut(name, "."); ok { // `o.Order`
		seen := d.exported(d.files[from].prefixed[prefix])
		for _, f := range d.declared[name] {
			if seen[f] {
				return f, true
			}
		}
		return 0, false
	}
	files := d.declared[name]
	if slices.Contains(files, from) {
		return from, true
	}
	for _, f := range files {
		if slices.Contains(d.files[from].library, f) {
			return f, true
		}
	}
	if len(files) == 0 || strings.HasPrefix(name, "_") {
		return 0, false
	}
	seen := d.sees(from)
	for _, f := range files {
		if seen[f] {
			return f, true
		}
	}
	return 0, false
}

func (d *dartIndex) classNamed(name string, from int64) dartClass {
	if file, ok := d.declaring(name, from); ok {
		if t, isType := d.files[file].types[name]; isType {
			return dartClass{t, file}
		}
	}
	return dartClass{}
}

// typeOf reads a written type, nil for one that says nothing.
func (d *dartIndex) typeOf(written string, at dartScope) *dartType {
	name, args := dart.SplitType(written)
	if name == "" || name == "dynamic" {
		return nil
	}
	if t, ok := at.given[name]; ok {
		return t
	}
	for _, p := range at.class.Params {
		if param, bound, _ := strings.Cut(p, ":"); param == name && at.depth < maxDartDepth {
			at.depth++
			return d.typeOf(bound, at) // all that is known of it inside the class
		}
	}
	t := &dartType{name: name, class: d.classNamed(name, at.file)}
	for _, a := range args {
		t.args = append(t.args, d.typeOf(a, at))
	}
	if t.class.Alias != "" && at.depth < maxDartDepth {
		return d.typeOf(t.class.Alias, t.inside(t.class, at.depth+1))
	}
	return t
}

func (d *dartIndex) typesOf(written []string, at dartScope) []*dartType {
	var out []*dartType
	for _, w := range written {
		out = append(out, d.typeOf(w, at))
	}
	return out
}

// inside is the scope of the members of t, seen from depth.
func (t *dartType) inside(class dartClass, depth int) dartScope {
	s := dartScope{file: class.file, class: class, given: map[string]*dartType{}, depth: depth}
	for i, p := range class.Params {
		if name, _, _ := strings.Cut(p, ":"); i < len(t.args) && t.args[i] != nil {
			s.given[name] = t.args[i]
		}
	}
	return s
}

// climb visits t, what extensions add to it, then what it is made from, until
// visit says it is done. The order is the one Dart runs a member by: a mixin,
// then the superclass with all above it. The interfaces of all these come last,
// as they only declare what another type has the code of.
func (d *dartIndex) climb(t *dartType, from int64, depth int, visit func(dartClass, dartScope) bool) bool {
	type key struct {
		name string
		file int64
	}
	seen := map[key]bool{}
	next, interfaces := []*dartType{t}, []*dartType(nil)
	for len(next) > 0 {
		t := next[0]
		if next = next[1:]; t != nil && !seen[key{t.name, t.class.file}] {
			seen[key{t.name, t.class.file}] = true
			for _, x := range append([]dartClass{t.class}, d.extensionsOf(t, from)...) {
				if x.Name != "" && visit(x, t.inside(x, depth)) {
					return true
				}
			}
			next = append(d.typesOf(t.class.Supers, t.inside(t.class, depth)), next...)
			interfaces = append(interfaces, d.typesOf(t.class.Interfaces, t.inside(t.class, depth))...)
		}
		if len(next) == 0 {
			next, interfaces = interfaces, nil
		}
	}
	return false
}

// extensionsOf are those the file can use on t.
func (d *dartIndex) extensionsOf(t *dartType, from int64) []dartClass {
	var out []dartClass
	for _, x := range d.extensions[t.name] {
		if slices.Contains(d.files[from].library, x.file) || d.sees(from)[x.file] {
			out = append(out, x)
		}
	}
	return out
}

// follow returns the type a chain leads to, or nil.
func (d *dartIndex) follow(chain string, at dartScope) *dartType {
	if chain == "" || at.depth > maxDartDepth {
		return nil
	}
	at.depth++
	steps := strings.Split(chain, "/")
	name, given := givenType(steps[0])
	t := d.root(name, at)
	if t == nil && given != "" {
		t = d.typeOf(given, at)
	}
	for _, s := range steps[1:] {
		name, given = givenType(s)
		if t != nil {
			t = d.step(t, name, at)
		}
		if t == nil && given != "" {
			t = d.typeOf(given, at)
		}
	}
	return t
}

// givenType splits `get<Cart>` in the member called and the type it was given.
// Where no declaration tells what the call returns, it is that: a container's
// `getIt.get<Cart>()`, a provider's `context.read<Cart>()`.
func givenType(step string) (name, given string) {
	name, given, ok := strings.Cut(step, "<")
	if !ok || strings.HasPrefix(step, ":") {
		return step, ""
	}
	return name, strings.TrimSuffix(given, ">")
}

func (d *dartIndex) root(name string, at dartScope) *dartType {
	if written, ok := strings.CutPrefix(name, ":"); ok {
		return d.typeOf(written, at)
	}
	own := at.self()
	switch name {
	case "this":
		return own
	case "super":
		return at.above()
	}
	if own != nil {
		if t, found := d.member(own, name, at); found {
			return t
		}
	}
	file, ok := d.declaring(name, at.file)
	if !ok {
		return nil
	}
	name = unprefixed(name)
	if chain, isVar := d.files[file].Vars[name]; isVar {
		return d.follow(chain, dartScope{file: file, depth: at.depth})
	}
	return d.typeOf(name, dartScope{file: file})
}

// self is the class around the code, its parameters standing for themselves.
func (at dartScope) self() *dartType {
	if at.class.Name == "" {
		return nil
	}
	t := &dartType{name: at.class.Name, class: at.class}
	for _, p := range at.class.Params {
		name, _, _ := strings.Cut(p, ":")
		t.args = append(t.args, at.given[name])
	}
	return t
}

// above is self with only what it is made from.
func (at dartScope) above() *dartType {
	t := at.self()
	if t != nil {
		t.name, t.class.Members = "super", nil
	}
	return t
}

// member returns the type of a member of t. found says t has one of the name,
// though its type may not be known.
func (d *dartIndex) member(t *dartType, name string, at dartScope) (typ *dartType, found bool) {
	d.climb(t, at.file, at.depth, func(c dartClass, inside dartScope) bool {
		chain, ok := c.Members[name]
		if ok {
			typ, found = d.follow(chain, inside), true
		}
		return ok
	})
	return typ, found
}

// step goes from t through one member, or into what t holds. The few members
// followed on a type of Dart itself give one of its elements, or the same again.
func (d *dartIndex) step(t *dartType, name string, at dartScope) *dartType {
	if t.name == "Function" { // a field `Wallet Function() open`, called as open() or open.call()
		if t = t.held(); t == nil || name == "call" {
			return t
		}
	}
	switch name {
	case dart.Await:
		if t.name != "Future" && t.name != "FutureOr" {
			return t
		}
		return t.held()
	case dart.Element:
		return t.held()
	}
	if next, found := d.member(t, name, at); found || t.class.Name != "" {
		return next
	}
	switch name {
	case "first", "last", "single", "firstOrNull", "lastOrNull", "singleOrNull", "elementAt",
		"firstWhere", "lastWhere", "singleWhere", "firstWhereOrNull", "removeAt", "removeLast", "value":
		return t.held()
	case "values":
		return &dartType{name: "Iterable", args: []*dartType{t.held()}}
	case "where", "toList", "toSet", "reversed", "skip", "take", "sublist", "timeout", "catchError", "whenComplete":
		return t
	}
	return nil
}

// held is what a collection or a future holds: a map's values, its last argument.
func (t *dartType) held() *dartType {
	if len(t.args) == 0 {
		return nil
	}
	return t.args[len(t.args)-1]
}

// resolveDart resolves every edge of a Dart file. No other lane sees one.
func (ix *Index) resolveDart(req Request) (r Result, ok, handled bool) {
	if ix.dart == nil || !ix.IsDartFile(req.SourceFileID) {
		return Result{}, false, false
	}
	d, name := ix.dart, req.Target
	at := d.scopeOf(req)
	if req.Kind == model.EdgeInherits || req.Kind == model.EdgeComposes {
		class := d.classNamed(name, req.SourceFileID)
		r, ok = d.result(name, class.file, req)
		return r, ok && class.Name != "", true
	}
	if req.FieldChain == "" && req.BaseConfidence > extract.ConfidenceNameCollision {
		r, ok = d.bare(name, at, req)
		return r, ok, true
	}
	t := d.follow(req.FieldChain, at)
	if t != nil {
		r, ok = d.memberSymbol(t, name, at, req)
		return r, ok, true
	}
	if req.Kind != model.EdgeCalls || dart.IsCommonName(name) {
		return Result{}, false, true
	}
	req.BaseConfidence = nameCollisionConfidence
	r, ok = ix.resolveByLeaf(name, req)
	return r, ok, true
}

// scopeOf is the file and class an edge was written in. The source of a call
// is a member of the class, or the class for its fields' initializers.
func (d *dartIndex) scopeOf(req Request) dartScope {
	at := dartScope{file: req.SourceFileID}
	owner, _, _ := strings.Cut(req.SourceQualified, ".")
	if t, ok := d.files[at.file].types[owner]; ok {
		at.class = dartClass{t, at.file}
		return at
	}
	for _, x := range d.extensions[owner] {
		if x.file != at.file {
			continue
		}
		at.class = d.classNamed(owner, at.file)
		if at.class.Name == "" { // `extension on BuildContext`
			at.class = x
		}
	}
	return at
}

// bare resolves a name written alone: a member of the class around it, else a
// function, variable or class of the file.
func (d *dartIndex) bare(name string, at dartScope, req Request) (Result, bool) {
	if own := at.self(); own != nil {
		if _, found := d.member(own, name, at); found {
			return d.memberSymbol(own, name, at, req)
		}
	}
	file, ok := d.declaring(name, at.file)
	if !ok {
		return Result{}, false
	}
	return d.result(unprefixed(name), file, req)
}

// unprefixed is a name without the prefix of the import it is read under.
func unprefixed(name string) string { return name[strings.LastIndex(name, ".")+1:] }

// memberSymbol finds the member of t. One with no symbol is a field.
func (d *dartIndex) memberSymbol(t *dartType, name string, at dartScope, req Request) (r Result, ok bool) {
	d.climb(t, at.file, at.depth, func(c dartClass, _ dartScope) bool {
		if _, declared := c.Members[name]; !declared {
			return false
		}
		r, ok = d.result(c.Name+"."+name, c.file, req)
		if on := d.symbols[dartName{t.name, t.class.file}]; ok && c.Name != t.name {
			r.MadeOn = on.ID
		}
		return true
	})
	return r, ok
}

// result is the symbol of a name in a file, unless the edge would lead from a
// symbol to itself by a mere read: a setter and its getter are one.
func (d *dartIndex) result(qualified string, file int64, req Request) (Result, bool) {
	s, ok := d.symbols[dartName{qualified, file}]
	if !ok || req.Kind == model.EdgeReferences && file == req.SourceFileID && qualified == req.SourceQualified {
		return Result{}, false
	}
	return Result{SymbolID: s.ID, Confidence: req.BaseConfidence}, true
}
