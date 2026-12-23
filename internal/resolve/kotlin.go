package resolve

// kotlin.go is the Kotlin package lane. A Kotlin file writes a name the way
// the compiler looks it up: in an enclosing class first, then an explicit
// import (`import a.b.C`, `import a.b.c as d`), then its own package, then a
// star import (`import a.b.*`), and last Kotlin's default imports (kotlin.*,
// java.lang.*). The extractor qualifies every declaration with its package
// and carries the file's imports on every edge (extract/kotlin Scope); this
// lane rewrites the written name to the packaged symbol that lookup reaches,
// then hands it to the name-keyed lanes.
//
// Unlike C#, a parent package is not in scope: `shop.Config` is invisible
// from `shop.orders` without an import, so the outward walk stops at the
// package. A name that only a default import provides is the standard
// library's: it never binds a same-named repo class in another package.
// Kotlin calls into Java stay unresolved (filterByLanguage, by design).

import (
	"strings"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/extract/kotlin"
	"github.com/luuuc/sense/internal/model"
)

// BaseName qualifies the base type an `inherits` edge names as written, the
// way the C#, Kotlin and Swift lanes qualify any written name: the inherited-method
// walk is keyed by qualified names, so a namespaced or packaged class must
// reach its qualified base. Any other language's name comes back unchanged.
func (ix *Index) BaseName(fileID int64, source, written string, usings []extract.Using) string {
	req := Request{
		Target: written, Kind: model.EdgeInherits, BaseConfidence: extract.ConfidenceStatic,
		SourceFileID: fileID, SourceQualified: source, Usings: usings,
	}
	req.Target = ix.csharpTarget(req)
	req.Target, _ = ix.kotlinTarget(req)
	ix.swiftTarget(&req)
	return req.Target
}

// IsKotlinFile reports whether fileID is a Kotlin source.
func (ix *Index) IsKotlinFile(fileID int64) bool { return ix.fileLang[fileID] == "kotlin" }

// kotlinTarget returns req.Target rewritten to the packaged name Kotlin
// lookup reaches from the source, or unchanged when the source is not
// Kotlin, the edge is an import, the target is `this.`/`super.`, or no scope
// names it. refused reports a name only a default import provides.
func (ix *Index) kotlinTarget(req Request) (target string, refused bool) {
	t := req.Target
	if !ix.IsKotlinFile(req.SourceFileID) || req.Kind == model.EdgeImports ||
		strings.HasPrefix(t, "this.") || strings.HasPrefix(t, "super.") {
		return t, false
	}
	pkg := req.SourceQualified
	for ; pkg != "" && ix.kotlinHas(pkg, req, anyKind); pkg = trimLastSegment(pkg, ".") {
		if ix.kotlinDeclaresType(pkg, t, req) || ix.kotlinOwnMethod(pkg, t, req) {
			return pkg + "." + t, false
		}
	}
	if aliased, ok := aliasedImport(t, req.Usings); ok { // an explicit import maps its simple name
		return aliased, false
	}
	if ix.kotlinDeclares(pkg, t, req) {
		return joinQualified(pkg, t), false
	}
	if star := ix.kotlinStarImported(t, req); star != "" {
		return star + "." + t, false
	}
	head, _, _ := strings.Cut(t, ".")
	return t, kotlin.IsDefaultImport(head)
}

// kotlinDeclares reports whether pkg declares what t names: the type its
// first segment names, or for a bare call a top-level function.
func (ix *Index) kotlinDeclares(pkg, t string, req Request) bool {
	if ix.kotlinDeclaresType(pkg, t, req) {
		return true
	}
	return !strings.Contains(t, ".") &&
		ix.kotlinHas(joinQualified(pkg, t), req, func(k model.SymbolKind) bool { return k == model.KindFunction })
}

// kotlinDeclaresType reports whether scope declares the type t's first
// segment names.
func (ix *Index) kotlinDeclaresType(scope, t string, req Request) bool {
	head, _, _ := strings.Cut(t, ".")
	return ix.kotlinHas(joinQualified(scope, head), req, isCSharpType)
}

// kotlinOwnMethod reports whether a bare call t names a method of the class
// scope: `audit()` inside OrderService is OrderService.audit.
func (ix *Index) kotlinOwnMethod(scope, t string, req Request) bool {
	return req.Kind == model.EdgeCalls && !strings.Contains(t, ".") &&
		ix.kotlinHas(scope+"."+t, req, func(k model.SymbolKind) bool { return k == model.KindMethod })
}

// kotlinStarImported returns the one star-imported package that declares
// t, or "" when none does or several do (the compiler would reject the
// file, so the lane does not pick).
func (ix *Index) kotlinStarImported(t string, req Request) string {
	found := ""
	for _, u := range req.Usings {
		if u.Alias != "" || !ix.kotlinDeclares(u.Target, t, req) {
			continue
		}
		if found != "" && found != u.Target {
			return ""
		}
		found = u.Target
	}
	return found
}

// kotlinHas reports whether a Kotlin symbol of this qualified name and an
// accepted kind exists that the source may bind: production code never
// binds into a test file.
func (ix *Index) kotlinHas(qualified string, req Request, accept func(model.SymbolKind) bool) bool {
	matches := filterByLanguage(ix.byQualified[qualified], "kotlin")
	for _, m := range filterByTestDirection(matches, ix.fileIsTest[req.SourceFileID], ix.fileIsTest) {
		if accept(m.Kind) {
			return true
		}
	}
	return false
}

func anyKind(model.SymbolKind) bool { return true }

// joinQualified prefixes name with scope, the root package being "".
func joinQualified(scope, name string) string {
	if scope == "" {
		return name
	}
	return scope + "." + name
}

// kotlinLeafRefused applies decision 0003's second clause to the leaf
// fallback: a Kotlin call on a type no lane found (`ids.map {}` on a List)
// whose method is a common name would bind any same-named method in the
// repo, so it binds nothing. A bare call is not refused: it names no type.
func (ix *Index) kotlinLeafRefused(name, sep string, req Request) bool {
	return sep != "" && ix.IsKotlinFile(req.SourceFileID) && kotlin.IsCommonName(name)
}
