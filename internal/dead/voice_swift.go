package dead

import (
	"strings"

	"github.com/luuuc/sense/internal/model"
)

// swiftVoice is the Swift language voice. The compiler binds every Swift call
// by name inside the module, so a name written nowhere is dead unless
// something runs it without naming it: the Objective-C runtime and Interface
// Builder (an override, `@objc`, `@IBAction`), a framework calling the
// requirement of a protocol it owns, or the compiler itself (a result builder,
// a property wrapper). Each of those raises a hand, and the public API of a
// package does too.
type swiftVoice struct{}

func (swiftVoice) Lang() string { return "swift" }

func (swiftVoice) Inspect(s Symbol, f Facts) *Reason {
	if _, ok := f.SwiftRuntimeNames[s.Name]; ok || swiftCompilerNames[s.Name] {
		return reasonPtr(ReasonSwiftRuntime)
	}
	if answersToSwiftBase(s, f) {
		return reasonPtr(ReasonSwiftConformance)
	}
	if s.Visibility == "public" {
		return reasonPtr(ReasonSwiftPublic)
	}
	return nil
}

// answersToSwiftBase reports whether a base may be what reaches s: s is a type
// whose own base is not known, or a member that a protocol may ask for. A
// private member cannot answer to a base of its type.
func answersToSwiftBase(s Symbol, f Facts) bool {
	if swiftRequirements[s.Name] {
		return true
	}
	switch s.Kind {
	case "function":
		return false
	case "method":
		if _, asked := f.InterfaceMethodNames[s.Name]; asked {
			return true
		}
	default:
		if _, open := f.SwiftOpenTypes[s.Name]; open {
			return true
		}
	}
	_, open := f.SwiftOpenTypes[swiftParent(s.Qualified)]
	return open && s.Visibility != "private"
}

// swiftParent is the bare name of the type s is declared in, or "".
func swiftParent(qualified string) string {
	i := strings.LastIndex(qualified, ".")
	if i < 0 {
		return ""
	}
	parent := qualified[:i]
	return parent[strings.LastIndex(parent, ".")+1:]
}

// swiftCompilerNames are the members the compiler calls from syntax that
// never writes them: result builders, property wrappers, callable values,
// string interpolation.
var swiftCompilerNames = map[string]bool{
	"buildBlock": true, "buildExpression": true, "buildOptional": true, "buildEither": true, "buildArray": true,
	"buildLimitedAvailability": true, "buildPartialBlock": true, "buildFinalResult": true, "buildIf": true,
	"wrappedValue": true, "projectedValue": true, "callAsFunction": true, "dynamicallyCall": true,
	"appendInterpolation": true, "appendLiteral": true, "makeIterator": true, "next": true,
}

// swiftRequirements are the members the known protocols ask for.
var swiftRequirements = func() map[string]bool {
	out := map[string]bool{}
	for _, members := range model.SwiftKnownProtocols {
		for _, m := range members {
			out[m] = true
		}
	}
	return out
}()

// swiftUsesItself is the SQL that holds for an edge e to s written inside s: a
// Swift type whose own members name its constants is not used by that.
const swiftUsesItself = `f.language = 'swift' AND EXISTS (
	SELECT 1 FROM sense_symbols inside WHERE inside.id = e.source_id
	AND substr(inside.qualified, 1, length(s.qualified) + 1) = s.qualified || '.')`

// keepDeadSwiftTypes takes the Swift types proven dead out of live, the types
// kept for having a used member. Code outside a type writes its name to reach
// a member, so when the name is written nowhere only the type uses itself.
func keepDeadSwiftTypes(live map[int64]struct{}, candidates []Symbol, a *Arbiter, f Facts) {
	for _, s := range candidates {
		if _, ok := live[s.ID]; ok && s.Language == "swift" && a.decideOne(s, f).Verdict == VerdictDead {
			delete(live, s.ID)
		}
	}
}

// isSwiftEntryPoint reports whether s runs by construction: the `body` SwiftUI
// reads whenever it shows the view, which is as alive as its view, or test
// code, which Swift keeps in a target named for it (`ShopTests/`). What a tool
// writes to a Generated directory is left out too: it is the tool's to remove.
func isSwiftEntryPoint(s Symbol) bool {
	if s.Language != "swift" {
		return false
	}
	return s.Kind == "method" && s.Name == model.SwiftUIViewBody || model.InSwiftTestTarget(s.File) ||
		strings.Contains("/"+s.File, "/Generated/")
}

func init() {
	registerReasons(map[string]reasonSpec{
		ReasonSwiftRuntime: {
			priority: 30,
			hint:     "runs without being named: an override, an attributed declaration (@objc, @IBAction, @main, @Test), or a member the compiler calls (buildBlock, wrappedValue); check what the attribute or superclass does before removing",
			verify:   "The Objective-C runtime, Interface Builder, a test runner or the compiler can run these without writing their name. Check the attribute or the superclass, and search .storyboard, .xib and .plist files for the name, before removing.",
		},
		ReasonSwiftConformance: {
			priority: 35,
			hint:     "its type states a superclass or protocol, so a framework may call this member or find this type through it; check the base's requirements before removing",
			verify:   "The type has a base whose requirements a framework can call (a delegate method, a UIKit class, an AppIntent). Check whether the member is one of the base's requirements, or whether the framework finds the type by itself, before removing.",
		},
		ReasonSwiftPublic: {
			priority: 55,
			hint:     "public declaration that no Swift code in this repo names; a package's users may; confirm nobody outside the repo imports it before removing",
			verify:   "Public Swift declarations can be used by another repo that imports the package. Confirm the package has no outside users, then remove.",
		},
	})
}
