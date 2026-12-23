package resolve

// swift.go binds what Swift code reaches through a property. The extractor
// types a receiver from what its own file declares and leaves the rest as a
// FieldChain: `model.client.fetch()` is "OrdersModel.client" when model is an
// OrdersModel declared elsewhere, and a call in an extension names a property
// of a type in another file. The lane walks the field table scan builds from
// composes edges (WithFieldTypes) and binds Client.fetch.
//
// A typed call whose type has no such member, itself or by inheritance, is a
// guess however certain the type: `Endpoint.translate(id: 1)` builds an enum
// case, which is no symbol. The leaf fallback keeps it below blast's floor
// (isUnverifiedCrossScope).

import (
	"strings"
	"unicode"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/extract/swift"
	"github.com/luuuc/sense/internal/model"
)

// IsSwiftFile reports whether fileID is a Swift source.
func (ix *Index) IsSwiftFile(fileID int64) bool { return ix.fileLang[fileID] == "swift" }

// WithSwiftBases adds the bases of Swift types whose files this scan did not
// read to the inheritance the lane walks, and returns the Index for chaining.
func (ix *Index) WithSwiftBases(bases map[string][]string) *Index {
	if ix.ancestry == nil {
		ix.ancestry = map[string][]string{}
	}
	for typ, names := range bases {
		ix.ancestry[typ] = append(ix.ancestry[typ], names...)
	}
	return ix
}

// WithSwiftSignatures adds the functions Swift extensions declare, each with
// its argument labels (`Task.sleep(for:)`), and returns the Index.
func (ix *Index) WithSwiftSignatures(signatures map[string]struct{}) *Index {
	ix.swiftSignatures = make(map[string][]string, len(signatures))
	for s := range signatures {
		if name, labels, ok := strings.Cut(s, "("); ok {
			ix.swiftSignatures[name] = append(ix.swiftSignatures[name], "("+labels)
		}
	}
	return ix
}

// swiftTarget rewrites a Swift request to the symbol Swift lookup reaches:
// the member a field chain ends on, a member or nested type of an enclosing
// type for a bare name, or the name without its module. A receiver without a
// witness leaves the bare name at ConfidenceNameCollision, refused for a
// common one. refused also covers an import, since a module has no symbol,
// and a type name no scope declares, since a nested type of some other type
// cannot be reached by its bare name.
func (ix *Index) swiftTarget(req *Request) (refused bool) {
	if !ix.IsSwiftFile(req.SourceFileID) {
		return false
	}
	switch {
	case req.Kind == model.EdgeImports:
		return true
	case req.FieldChain != "":
		typ := ix.swiftChainType(*req)
		switch {
		case req.Target == "": // the type itself, `.environmentObject(app.session)`
			req.Target = typ
			return typ == ""
		case typ != "":
			req.Target = typ + "." + req.Target
			return false
		}
		return swiftGuess(req)
	case req.BaseConfidence <= extract.ConfidenceUnresolved && !strings.Contains(req.Target, "."):
		return false // already a guess at a member of an unknown type
	}
	written := req.Target
	if ix.swiftOwnUnseen(req.SourceQualified, written) {
		return true
	}
	if req.Target = ix.swiftQualified(req.SourceQualified, written); req.Target != written {
		req.swiftAround = ix.swiftTypeAround(req.SourceQualified, written)
		return false
	}
	req.Target, req.swiftModule = ix.swiftWithoutModule(written)
	req.swiftWritten = true
	if strings.Contains(req.Target, ".") || len(ix.byQualified[req.Target]) > 0 {
		return false
	}
	if unicode.IsUpper([]rune(req.Target + "_")[0]) {
		return true
	}
	return swiftGuess(req)
}

// swiftUnseenMember settles a member that a protocol asks of a concrete type
// and the index has no symbol for on it. The type has its own all the same, so
// what the code reaches is not the protocol's declaration: refused. On a class
// or struct of the repo that is a stored property, `order.siteID`; on a type
// the repo only extends it is the framework's, `UIApplication.shared.open(url)`.
// Such an outside type may also have its own version of a member the protocol
// implements, which cannot be read here: a guess.
func (ix *Index) swiftUnseenMember(req *Request) (refused bool) {
	typ := trimLastSegment(req.Target, ".")
	if typ == "" || !ix.IsSwiftFile(req.SourceFileID) || !ix.swiftConcrete(typ) {
		return false
	}
	asked, implemented := ix.swiftAsksFor(typ, req.Target[len(typ)+1:])
	if asked && implemented && !ix.swiftDeclares(typ) {
		req.BaseConfidence = extract.ConfidenceNameCollision
	}
	return asked && !implemented
}

// swiftOutsideOverload reports a call to a framework's function that the repo
// has another of by the same name: `Task.sleep(nanoseconds:)` where the repo
// adds `Task.sleep(for:)`. It looks at a member of a type the repo only
// extends, reached directly or by inheritance, and refuses the call when no
// version the repo declares takes its labels.
func (ix *Index) swiftOutsideOverload(req *Request) (refused bool) {
	typ := trimLastSegment(req.Target, ".")
	if typ == "" || req.Labels == "" || !ix.IsSwiftFile(req.SourceFileID) {
		return false
	}
	name := req.Target[len(typ)+1:]
	if req.swiftAround != "" {
		typ = req.swiftAround
	}
	outside := false
	for _, t := range ix.swiftLineage(typ) {
		if len(ix.byQualified[t+"."+name]) == 0 {
			continue
		}
		signatures := ix.swiftSignatures[t+"."+name]
		if len(signatures) == 0 || ix.swiftDeclares(t) && ix.swiftDeclares(typ) {
			return false // a property, or the repo's own, whose every version it declares
		}
		for _, declared := range signatures {
			if swift.Accepts(declared, req.Labels) {
				return false
			}
		}
		outside = true
	}
	return outside
}

// swiftOwnUnseen reports whether a bare name is a member of the innermost type
// around scope that knows it, and one with no symbol: `siteID` in an extension
// of Order, `show(next, sender: self)` in a view controller. No protocol, outer
// type or global function of that name is what the code means.
func (ix *Index) swiftOwnUnseen(scope, name string) bool {
	for ; scope != ""; scope = trimLastSegment(scope, ".") {
		if ix.swiftDeclares(scope) && ix.swiftConcrete(scope) {
			if asked, implemented := ix.swiftAsksFor(scope, name); asked || implemented {
				return !implemented
			}
		}
	}
	return false
}

// swiftConcrete reports whether typ has a member of its own for each one its
// protocols ask for: a class or struct, whatever typealias shares its name, or
// a type declared outside the repo. An enum stores nothing, so what it lacks a
// symbol for is not known.
func (ix *Index) swiftConcrete(typ string) bool {
	class, declared := false, false
	for _, m := range ix.byQualified[typ] {
		if m.Language != "swift" {
			continue
		}
		if m.Kind == model.KindInterface {
			return false
		}
		class = class || m.Kind == model.KindClass
		declared = declared || m.Kind == model.KindType
	}
	return class || !declared
}

// swiftAsksFor reports whether a protocol typ adopts requires name, and
// whether anything in typ's lineage implements it.
func (ix *Index) swiftAsksFor(typ, name string) (asked, implemented bool) {
	if len(ix.byQualified[typ+"."+name]) > 0 {
		return false, true // an extension of typ adds it
	}
	for _, t := range ix.swiftLineage(typ) {
		for _, m := range ix.byQualified[t+"."+name] {
			asked = asked || m.Receiver == extract.ReceiverRequirement || m.Receiver == extract.ReceiverDefault
			implemented = implemented || m.Receiver != extract.ReceiverRequirement
		}
	}
	return asked, implemented
}

// swiftGuess leaves req to the leaf fallback, below blast's floor.
func swiftGuess(req *Request) (refused bool) {
	req.BaseConfidence = extract.ConfidenceNameCollision
	return swift.IsCommonName(req.Target)
}

// swiftChainType walks a chain to the type its last property holds, or "".
// A field's type is written in the scope of the type that declares it.
func (ix *Index) swiftChainType(req Request) string {
	hops := strings.Split(req.FieldChain, ".")
	typ, rest := hops[0], hops[1:]
	// The root may itself be dotted (`Shop.Cart.items`): take every hop that
	// still names a type.
	typ = ix.swiftQualified(req.SourceQualified, typ)
	for len(rest) > 1 && ix.swiftDeclares(typ+"."+rest[0]) {
		typ, rest = typ+"."+rest[0], rest[1:]
	}
	for _, field := range rest {
		held := ix.fieldTypes[typ][field]
		if held == "" {
			return ""
		}
		held, _ = ix.swiftWithoutModule(held)
		typ = ix.swiftQualified(typ, held)
	}
	if !ix.swiftDeclares(typ) {
		return ""
	}
	return typ
}

// swiftQualified returns the name a written one has where scope sees it:
// `Cart` inside Shop is Shop.Cart when Shop declares one, and a bare call
// `pay()` is the enclosing type's, its base's, or its protocol's. The
// innermost scope wins, and a name no scope has comes back as written.
func (ix *Index) swiftQualified(scope, written string) string {
	head, _, _ := strings.Cut(written, ".")
	for ; scope != ""; scope = trimLastSegment(scope, ".") {
		if owner := ix.swiftOwner(scope, head); owner != "" {
			return owner + "." + written
		}
	}
	return written
}

// swiftTypeAround returns the innermost type around scope that has a bare
// name, itself or by inheritance, or "" for a dotted one.
func (ix *Index) swiftTypeAround(scope, name string) string {
	if strings.Contains(name, ".") {
		return ""
	}
	for scope != "" && ix.swiftOwner(scope, name) == "" {
		scope = trimLastSegment(scope, ".")
	}
	return scope
}

// swiftOwner returns the type declaring name that typ is or inherits from,
// or "". A concrete type has its own version of what a protocol only asks of
// it, so that does not count there (see swiftUnseenMember).
func (ix *Index) swiftOwner(typ, name string) string {
	if ix.swiftConcrete(typ) {
		asked, implemented := ix.swiftAsksFor(typ, name)
		if asked && (!implemented || !ix.swiftDeclares(typ)) {
			return ""
		}
	}
	for _, t := range ix.swiftLineage(typ) {
		for _, m := range ix.byQualified[t+"."+name] {
			if m.Language == "swift" {
				return t
			}
		}
	}
	return ""
}

// swiftLineage lists typ and what it inherits from, nearest first.
func (ix *Index) swiftLineage(typ string) []string {
	var out []string
	seen := map[string]bool{}
	frontier := []string{typ}
	for depth := 0; depth <= maxAncestryDepth && len(frontier) > 0; depth++ {
		var next []string
		for _, t := range frontier {
			if seen[t] {
				continue
			}
			seen[t] = true
			out = append(out, t)
			next = append(next, ix.ancestry[t]...)
		}
		frontier = next
	}
	return out
}

// swiftDeclares reports whether some Swift file declares the type qualified.
func (ix *Index) swiftDeclares(qualified string) bool {
	for _, m := range ix.byQualified[qualified] {
		if m.Language == "swift" && isCSharpType(m.Kind) {
			return true
		}
	}
	return false
}

// swiftLeafRefused keeps two kinds of Swift edge out of the leaf fallback. A
// property read names one member of one type, and a stored property has no
// symbol, so matching it by name alone would bind an unrelated type's. A
// common name on a type the repo does not declare it on is decision 0003's.
func (ix *Index) swiftLeafRefused(name, sep string, req Request) bool {
	return ix.IsSwiftFile(req.SourceFileID) &&
		(req.Kind == model.EdgeReferences || sep != "" && swift.IsCommonName(name))
}
