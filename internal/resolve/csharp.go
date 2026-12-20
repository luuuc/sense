package resolve

// csharp.go is the C# namespace lane. A C# file writes a type the way the
// compiler looks it up: by its simple name, found first in an enclosing class
// or namespace (innermost outward), then in a namespace the file imports with
// `using`. The extractor qualifies every declaration with its namespace and
// keeps each written name as written (`IOrderService.Find`, `new Order()`),
// carrying the file's usings on every edge (extract/csharp Scope). This lane
// rewrites the written name to the namespaced symbol that lookup reaches, then
// hands it to the name-keyed lanes, so an exact hit, an inherited method or
// the leaf fallback all start from the right type.
//
// Two types of one name in different namespaces (two `Validate`s, five
// `ProductController`s) are what this separates: without it the bare name
// binds whichever the index met first. When two imported namespaces both
// declare the name, the lane does not pick: the C# compiler would reject the
// file, so the collision is the index merging projects, and the written text
// falls through to the legacy lanes as before.

import (
	"strings"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/extract/csharp"
	"github.com/luuuc/sense/internal/model"
)

// IsCSharpFile reports whether fileID is a C# source.
func (ix *Index) IsCSharpFile(fileID int64) bool { return ix.fileLang[fileID] == "csharp" }

// CSharpBaseName qualifies the base type an `inherits` edge names as written,
// the same way the lane qualifies any written name. The inherited-method walk
// is keyed by qualified names, so a namespaced class must reach its namespaced
// base. Any other language's name comes back unchanged.
func (ix *Index) CSharpBaseName(fileID int64, source, written string, usings []extract.Using) string {
	return ix.csharpTarget(Request{Target: written, SourceFileID: fileID, SourceQualified: source, Usings: usings})
}

// csharpTarget returns req.Target rewritten to the namespaced name C# lookup
// reaches from the source, or unchanged when the source is not C#, the target
// is `this.`/`base.` (rewriteReceiver's job), or no scope names it.
func (ix *Index) csharpTarget(req Request) string {
	t := req.Target
	if !ix.IsCSharpFile(req.SourceFileID) || strings.HasPrefix(t, "this.") || strings.HasPrefix(t, "base.") ||
		extract.IsSyntheticQualified(t) {
		return t
	}
	for scope := req.SourceQualified; scope != ""; scope = trimLastSegment(scope, ".") {
		if ix.csharpNames(scope, t, req) || ix.csharpOwnMethod(scope, t, req) {
			return scope + "." + t
		}
	}
	if aliased, ok := csharpAliased(t, req.Usings); ok {
		return aliased
	}
	if ns := ix.csharpImported(t, req); ns != "" {
		return ns + "." + t
	}
	return t
}

// csharpAliased rewrites t when its first segment is a using alias
// (`using Settings = Bit.Core.Settings;`). An alias beats a type the plain usings
// import, as in C#; the alias's own target is taken as written.
func csharpAliased(t string, usings []extract.Using) (string, bool) {
	head, rest, dotted := strings.Cut(t, ".")
	for _, u := range usings {
		if u.Alias == "" || u.Alias != head {
			continue
		}
		if dotted {
			return u.Target + "." + rest, true
		}
		return u.Target, true
	}
	return "", false
}

// csharpNames reports whether t, written where scope is visible, names
// something declared in scope: a type its first segment names, or, for a
// qualified t, the symbol it spells out in full (`Settings.GlobalSettings`
// written inside `Bit.Core`).
func (ix *Index) csharpNames(scope, t string, req Request) bool {
	head, _, dotted := strings.Cut(t, ".")
	if ix.csharpHas(scope+"."+head, req, isCSharpType) {
		return true
	}
	return dotted && ix.csharpHas(scope+"."+t, req, func(model.SymbolKind) bool { return true })
}

// csharpOwnMethod reports whether a bare call t names a method declared by
// scope when scope is a type: `Recalculate()` inside class Order is
// Order.Recalculate. A namespace never declares a method, so this never binds
// across one.
func (ix *Index) csharpOwnMethod(scope, t string, req Request) bool {
	return ix.csharpBareMethod(scope, t, req) && ix.csharpHas(scope, req, isCSharpType)
}

// csharpBareMethod reports whether a bare call t names a method of typ. A
// constructor is indexed as typ.typ, but `typ()` is never a call to it: the
// `new typ()` that is reaches the class instead.
func (ix *Index) csharpBareMethod(typ, t string, req Request) bool {
	return req.Kind == model.EdgeCalls && !strings.Contains(t, ".") &&
		!strings.HasSuffix("."+typ, "."+t) &&
		ix.csharpHas(typ+"."+t, req, func(k model.SymbolKind) bool { return k == model.KindMethod })
}

// csharpImported returns the one import that names t, or "" when none does
// or several do: a plain using's namespace, or for a bare call the type a
// `using static` imports the method from.
func (ix *Index) csharpImported(t string, req Request) string {
	found := ""
	for _, u := range req.Usings {
		if u.Alias != "" {
			continue // an alias: csharpAliased already had its turn
		}
		ns := u.Target
		named := ix.csharpNames(ns, t, req)
		if u.Static {
			named = ix.csharpBareMethod(ns, t, req)
		}
		if !named {
			continue
		}
		if found != "" && found != ns {
			return ""
		}
		found = ns
	}
	return found
}

// csharpHas reports whether a C# symbol of this qualified name and an accepted
// kind exists that the source may bind: production code never binds into a
// test file. `.` separates namespaces, types and members alike, so the kind is
// what tells a written type from a same-named method in an enclosing class;
// an unkinded ref is never a witness.
func (ix *Index) csharpHas(qualified string, req Request, accept func(model.SymbolKind) bool) bool {
	matches := filterByLanguage(ix.byQualified[qualified], "csharp")
	for _, m := range filterByTestDirection(matches, ix.fileIsTest[req.SourceFileID], ix.fileIsTest) {
		if accept(m.Kind) {
			return true
		}
	}
	return false
}

// isCSharpType reports a kind C# declares a type as: class (also struct and
// record), interface, or enum.
func isCSharpType(k model.SymbolKind) bool {
	return k == model.KindClass || k == model.KindInterface || k == model.KindType
}

// csharpLeafRefused applies decision 0003's second clause to the leaf
// fallback: a C# call on a type no lane found (`id.ToString()` on a Guid,
// `ids.Select(...)` on a List) whose method is a common name would bind any
// same-named method in the repo, so it binds nothing. A bare call is not
// refused: it never names a type.
func (ix *Index) csharpLeafRefused(name, sep string, req Request) bool {
	return sep != "" && ix.IsCSharpFile(req.SourceFileID) && csharp.IsCommonName(name)
}

// MediatorTargets returns every mediator:<Message> symbol a send site reaches:
// each handler file declares its own, so a notification with two handlers
// has two. Production never binds into a test file. nil for any other target.
func (ix *Index) MediatorTargets(req Request) []model.SymbolRef {
	if !strings.HasPrefix(req.Target, extract.PrefixMediator) {
		return nil
	}
	return filterByTestDirection(ix.byQualified[req.Target], ix.fileIsTest[req.SourceFileID], ix.fileIsTest)
}
