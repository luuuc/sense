package resolve

import (
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/extract/java"
	"github.com/luuuc/sense/internal/model"
)

// java.go looks a Java name up the way the compiler does: in the classes
// around it and their parents, then an explicit import, then its own package,
// then a star import. Names are indexed without their package, so a class here is a symbol
// and not a name: two of the same name keep their own parents and members.
//
// It also walks the chains the extractor leaves on a receiver whose type other
// files declare (extract/java/chain.go): `ctx.getPeContext().changeOwner()` is
// TbPeContext.changeOwner when TbContext, or a parent of it, declares
// `TbPeContext getPeContext()`.

// JavaClass is one class: two may share a name, not a name and a file.
type JavaClass struct {
	Name   string
	FileID int64
}

type javaIndex struct {
	classes map[int64]model.SymbolRef // by symbol id
	parents map[int64][]int64
	members map[JavaClass]map[string]extract.JavaMember
}

func (j javaIndex) add(r model.SymbolRef) {
	if r.Language == "java" && isTypeRef(r) {
		j.classes[r.ID] = r
	}
}

// AddJavaParent records a direct parent of a Java class, by symbol id. Other
// languages' classes are left out.
func (ix *Index) AddJavaParent(child, parent int64) {
	if ix.java.classes[child].ID != 0 && ix.java.classes[parent].ID != 0 {
		ix.java.parents[child] = append(ix.java.parents[child], parent)
	}
}

// WithJavaMembers attaches the type of each member chains go through, by class
// and member, and returns the Index for chaining. A type is written as in the
// file of its class, or in full when that file imports it.
func (ix *Index) WithJavaMembers(members map[JavaClass]map[string]extract.JavaMember) *Index {
	ix.java.members = members
	return ix
}

// IsJavaFile reports whether a file is written in Java.
func (ix *Index) IsJavaFile(fileID int64) bool { return ix.fileLang[fileID] == "java" }

// resolveJava resolves what names a class, then what names a method. handled is
// false for the rest.
func (ix *Index) resolveJava(req Request) (r Result, ok, handled bool) {
	if ix.fileLang[req.SourceFileID] != "java" {
		return Result{}, false, false
	}
	if namesJavaClass(req) {
		class, foreign := ix.javaClassNamed(req.Target, req)
		if class.ID != 0 {
			return Result{SymbolID: class.ID, Confidence: ix.javaConfidence(class, req)}, true, true
		}
		// `new Thread()`, or the Entry of `AbstractSet<Entry<K, V>>`, is found or it
		// is a library's: never a guess.
		if foreign || req.Kind == model.EdgeReferences || req.Kind == model.EdgeCalls && !strings.Contains(req.Target, ".") {
			return Result{}, false, true
		}
	}
	if req.Kind == model.EdgeCalls {
		return ix.resolveJavaCall(req)
	}
	return Result{}, false, false
}

// resolveJavaCall resolves a call on a known type or at the end of a chain. A
// method no class on the way up has is a guess by its name; one on a type the
// repo does not have (`list.size()`, Mockito's `verify`) is nothing.
func (ix *Index) resolveJavaCall(req Request) (r Result, ok, handled bool) {
	name, sep := unqualifiedNameSep(req.Target)
	var class model.SymbolRef
	switch {
	case req.FieldChain != "":
		if class = ix.javaChainEnd(req); class.ID == 0 { // the guess it was
			return Result{}, false, java.IsCommonName(name)
		}
		req.BaseConfidence = extract.ConfidenceStatic
	case sep != "." || req.BaseConfidence <= extract.ConfidenceNameCollision:
		return Result{}, false, false
	default:
		written := strings.TrimSuffix(req.Target, "."+name)
		var unsure bool
		class, unsure = ix.javaClassNamed(written, req)
		// A library's type has none of its methods here: one the file imports
		// from outside the repo, or one no class of the repo is named like.
		if _, imported := aliasedImport(written, req.Usings); class.ID == 0 && (imported || !unsure) {
			return Result{}, false, true
		}
	}
	var found []model.SymbolRef
	var madeOn int64
	ix.javaClimb(class, func(c model.SymbolRef) bool {
		for _, m := range ix.byQualified[c.Qualified+"."+name] {
			if m.FileID == c.FileID {
				found = append(found, m)
				if c.ID != class.ID && !ix.javaCopied(class, req) {
					madeOn = class.ID
				}
			}
		}
		return len(found) > 0
	})
	if len(found) > 0 {
		r = pickBest(found, req.SourceFileID, ix.javaConfidence(found[0], req))
		r.MadeOn = madeOn
		return r, true, true
	}
	if java.IsTypeName(name) { // `new SearchRequest.Builder()`: not any Builder
		return Result{}, false, true
	}
	r, ok = ix.resolveByLeaf(req.Target, req)
	r.Confidence = min(r.Confidence, nameCollisionConfidence)
	return r, ok, true
}

// namesJavaClass reports whether a request is for a class: a field's type, a
// base, what a base is written with, or `new Task()`, which a call to a method
// named like a class (`Assert.That()`) looks like.
func namesJavaClass(req Request) bool {
	name, _ := unqualifiedNameSep(req.Target)
	return req.Kind == model.EdgeComposes || req.Kind == model.EdgeInherits || req.Kind == model.EdgeReferences ||
		req.Kind == model.EdgeCalls && req.FieldChain == "" && java.IsTypeName(name)
}

// javaConfidence is req's, lowered when the class of target has a copy.
func (ix *Index) javaConfidence(target model.SymbolRef, req Request) float64 {
	class, _, _ := strings.Cut(target.Qualified, ".")
	if ix.javaCopied(model.SymbolRef{Qualified: class, FileID: target.FileID}, req) {
		return min(req.BaseConfidence, ambiguousConfidence)
	}
	return req.BaseConfidence
}

// javaClimb visits class, then its parents, one level at a time, and stops
// after a level where visit reports it is done.
func (ix *Index) javaClimb(class model.SymbolRef, visit func(model.SymbolRef) bool) {
	seen := map[int64]bool{class.ID: true}
	level := []model.SymbolRef{class}
	for depth := 0; depth <= maxAncestryDepth && len(level) > 0; depth++ {
		var above []model.SymbolRef
		done := false
		for _, c := range level {
			done = visit(c) || done
			for _, p := range ix.java.parents[c.ID] {
				if !seen[p] {
					seen[p] = true
					above = append(above, ix.java.classes[p])
				}
			}
		}
		if done {
			return
		}
		level = above
	}
}

// javaChainEnd is the class a chain leads to, or none.
func (ix *Index) javaChainEnd(req Request) model.SymbolRef {
	steps := strings.Split(req.FieldChain, java.ChainStep)
	class, _ := ix.javaClassNamed(steps[0], req)
	for _, member := range steps[1:] {
		class = ix.javaMemberType(class, member)
	}
	return class
}

// javaMemberType is the class a member gives, declared by class or the nearest
// parent that has it, or none.
func (ix *Index) javaMemberType(class model.SymbolRef, member string) (typ model.SymbolRef) {
	ix.javaClimb(class, func(c model.SymbolRef) bool {
		m, declared := ix.java.members[JavaClass{c.Qualified, c.FileID}][member]
		if declared {
			var stars []extract.Using
			for _, pkg := range strings.Fields(m.Stars) {
				stars = append(stars, extract.Using{Target: pkg})
			}
			typ, _ = ix.javaClassNamed(m.Type, Request{SourceFileID: c.FileID, SourceQualified: c.Qualified, Usings: stars})
		}
		return declared
	})
	return typ
}

// javaClassNamed finds the class a name written in req's source means. foreign
// says the repo has classes of the name, and it is none of them (java.lang.Enum
// needs no import) or it is not known which.
func (ix *Index) javaClassNamed(written string, req Request) (class model.SymbolRef, foreign bool) {
	for scope := req.SourceQualified; scope != ""; scope = trimLastSegment(scope, ".") {
		for _, outer := range ix.javaTypes(scope, req) {
			if outer.FileID != req.SourceFileID {
				continue
			}
			if class = ix.javaNested(outer, written, req); class.ID != 0 {
				return class, false
			}
		}
	}
	if path, ok := aliasedImport(written, req.Usings); ok {
		class = ix.javaClassAt(path, req)
		return class, class.ID == 0
	}
	named := ix.javaTypes(written, req)
	dir := ix.fileDir[req.SourceFileID]
	for _, near := range []func(model.SymbolRef) bool{
		func(c model.SymbolRef) bool { return c.FileID == req.SourceFileID },
		func(c model.SymbolRef) bool { return ix.fileDir[c.FileID] == dir },
		func(c model.SymbolRef) bool { return ix.javaPackage(c) == javaPackageDir(dir) },
		func(c model.SymbolRef) bool { return ix.javaStarImports(c, req.Usings) },
	} {
		if class, n := ix.onlyOne(named, near); n > 0 {
			return class, n > 1
		}
	}
	class = ix.javaClassAt(written, req)
	for _, u := range req.Usings {
		if class.ID == 0 && u.Alias == "" { // `import a.b.Outer.*`
			class = ix.javaClassAt(u.Target+"."+written, req)
		}
	}
	return class, class.ID == 0 && len(named) > 0
}

// javaNested finds the class written inside outer, or inside a parent of it. A
// class's own base is not looked for in its parents: they are what is being
// found. The parents of the classes around it are known, and do count.
func (ix *Index) javaNested(outer model.SymbolRef, written string, req Request) (nested model.SymbolRef) {
	ix.javaClimb(outer, func(c model.SymbolRef) bool {
		for _, t := range ix.javaTypes(c.Qualified+"."+written, req) {
			if t.FileID == c.FileID && nested.ID == 0 {
				nested = t
			}
		}
		return nested.ID != 0 || req.Kind == model.EdgeInherits && outer.Qualified == req.SourceQualified
	})
	return nested
}

// onlyOne returns the one class that passes, or none, and how many do. Copies
// of one class, the same full name in two modules, count as it: the first is
// taken, and javaCopied says so.
func (ix *Index) onlyOne(refs []model.SymbolRef, pass func(model.SymbolRef) bool) (one model.SymbolRef, n int) {
	for _, r := range refs {
		switch {
		case !pass(r):
		case n == 0:
			one, n = r, 1
		case ix.javaPackage(r) != ix.javaPackage(one):
			return model.SymbolRef{}, 2
		}
	}
	return one, n
}

// javaCopied reports whether another module has a class of the same full name,
// and the source is not in the module of either.
func (ix *Index) javaCopied(c model.SymbolRef, req Request) bool {
	dir := ix.fileDir[req.SourceFileID]
	if ix.fileDir[c.FileID] == dir {
		return false
	}
	return slices.ContainsFunc(ix.javaTypes(c.Qualified, req), func(o model.SymbolRef) bool {
		return o.FileID != c.FileID && ix.javaPackage(o) == ix.javaPackage(c)
	})
}

// javaTypes are the Java classes of a qualified name the source may use:
// production code never uses a test's.
func (ix *Index) javaTypes(qualified string, req Request) []model.SymbolRef {
	var out []model.SymbolRef
	for _, r := range ix.byQualified[qualified] {
		if ix.java.classes[r.ID].ID != 0 {
			out = append(out, r)
		}
	}
	return filterByTestDirection(out, ix.fileIsTest[req.SourceFileID], ix.fileIsTest)
}

// javaClassAt finds the class of a full path, a.b.Outer.Inner: Outer.Inner in a
// folder a/b, or the Inner a.b.Outer inherits.
func (ix *Index) javaClassAt(path string, req Request) model.SymbolRef {
	for i := strings.Index(path, "."); i >= 0; {
		in := func(c model.SymbolRef) bool { return ix.inJavaPackage(c, path[:i]) }
		if c, n := ix.onlyOne(ix.javaTypes(path[i+1:], req), in); n > 0 {
			return c
		}
		next := strings.Index(path[i+1:], ".")
		if next < 0 {
			break
		}
		i += 1 + next
	}
	outerPath := trimLastSegment(path, ".")
	if name, _ := unqualifiedNameSep(outerPath); !java.IsTypeName(name) {
		return model.SymbolRef{}
	}
	outer := ix.javaClassAt(outerPath, req)
	return ix.javaNested(outer, path[len(outerPath)+1:], req)
}

func (ix *Index) javaStarImports(c model.SymbolRef, usings []extract.Using) bool {
	return slices.ContainsFunc(usings, func(u extract.Using) bool {
		return u.Alias == "" && ix.inJavaPackage(c, u.Target)
	})
}

// inJavaPackage reports whether a class's folder is that of the package, which
// javac asks of a source tree.
func (ix *Index) inJavaPackage(c model.SymbolRef, pkg string) bool {
	return strings.HasSuffix("/"+ix.fileDir[c.FileID], "/"+strings.ReplaceAll(pkg, ".", "/"))
}

func (ix *Index) javaPackage(c model.SymbolRef) string { return javaPackageDir(ix.fileDir[c.FileID]) }

// javaPackageDir is a folder without the source root Maven and Gradle use, so
// that src/main/java/shop and src/test/java/shop are one package.
func javaPackageDir(dir string) string {
	parts := strings.Split(dir, "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == "src" && parts[i+2] == "java" {
			return strings.Join(parts[i+3:], "/")
		}
	}
	return dir
}

// javaDeclaredType narrows what a field's type or a base written in Java may
// name when no Java class has the name: a Kotlin type, and nothing of the web
// client in the same repo, whose logger.ts has a Logger too. It is never a
// test's from production code. Another language's request, or a call, is
// untouched.
func (ix *Index) javaDeclaredType(matches []model.SymbolRef, req Request) []model.SymbolRef {
	if ix.fileLang[req.SourceFileID] != "java" || (req.Kind != model.EdgeComposes && req.Kind != model.EdgeInherits) {
		return matches
	}
	own := filterByLanguage(matches, "kotlin")
	return filterByTestDirection(own, ix.fileIsTest[req.SourceFileID], ix.fileIsTest)
}

func isTypeRef(ref model.SymbolRef) bool {
	return ref.Kind == model.KindClass || ref.Kind == model.KindInterface || ref.Kind == model.KindType
}
