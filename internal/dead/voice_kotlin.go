package dead

import "strings"

// kotlinVoice is the Kotlin language voice. Kotlin runs through the shared
// langspec voice (Spring beans, JUnit tests and other annotated symbols are
// roots; every public symbol stays open-world) with one addition: a function
// Kotlin calls by convention rather than by name. `a + b` calls plus, `x[i]`
// get, `f()` on a value invoke, `val (a, b) = p` component1 and component2,
// `by lazy` getValue; the call site never writes the name, so neither an
// edge nor the mention harvest can see it. Such a function raises a hand.
//
// With that hole closed, Kotlin is dead-eligible (langspecDeadEligible): an
// explicitly private function with no caller whose name Kotlin code never
// writes falls through to the soundness gate.
type kotlinVoice struct{}

func (kotlinVoice) Lang() string { return "kotlin" }

// Inspect raises kotlin_convention for a function named by a Kotlin operator
// or by the JVM serialization contract, and otherwise answers as the langspec
// voice does.
func (kotlinVoice) Inspect(s Symbol, f Facts) *Reason {
	if (s.Kind == "function" || s.Kind == "method") && isKotlinConventionName(s.Name) {
		return reasonPtr(ReasonKotlinConvention)
	}
	return langspecVoice{lang: "kotlin"}.Inspect(s, f)
}

// kotlinConventionNames are the operator functions Kotlin calls from a
// symbol, a keyword or a destructuring (kotlinlang.org, Operator
// overloading), and the private methods the JVM serialization runtime calls
// by name.
var kotlinConventionNames = map[string]bool{
	"unaryPlus": true, "unaryMinus": true, "not": true, "inc": true, "dec": true,
	"plus": true, "minus": true, "times": true, "div": true, "rem": true,
	"rangeTo": true, "rangeUntil": true, "contains": true, "get": true, "set": true,
	"invoke": true, "plusAssign": true, "minusAssign": true, "timesAssign": true,
	"divAssign": true, "remAssign": true, "equals": true, "compareTo": true,
	"iterator": true, "next": true, "hasNext": true,
	"getValue": true, "setValue": true, "provideDelegate": true,
	"readObject": true, "writeObject": true, "readObjectNoData": true,
	"readResolve": true, "writeReplace": true,
}

// isKotlinConventionName reports whether name is one Kotlin or the JVM calls
// without writing it, componentN included.
func isKotlinConventionName(name string) bool {
	if kotlinConventionNames[name] {
		return true
	}
	n, ok := strings.CutPrefix(name, "component")
	return ok && n != "" && strings.Trim(n, "0123456789") == ""
}

func init() {
	registerReasons(map[string]reasonSpec{
		ReasonKotlinConvention: {
			priority: 30,
			hint:     "Kotlin operator or JVM convention function (plus, get, invoke, componentN, getValue, readResolve); its call site is a symbol or the runtime, never its name, so no caller is visible — check operator use on its type before removing",
			verify:   "Kotlin calls this function by convention: an operator (`a + b`, `x[i]`, `x()`, `in`, `==`), a destructuring (`val (a, b) = x`), a delegate (`by`), or the JVM serialization runtime. None writes its name, so Sense sees no caller. Check how its type is used before removing.",
		},
	})
}
