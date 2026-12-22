package dead

import "testing"

// A private function Kotlin calls by convention (an operator, a
// destructuring, a delegate, the JVM serialization runtime) raises a hand:
// its call site never writes its name.
func TestKotlinVoiceConventionFunctionsRaiseAHand(t *testing.T) {
	v := kotlinVoice{}
	for _, name := range []string{"plus", "get", "invoke", "compareTo", "getValue", "component1", "component12", "readResolve"} {
		assertReason(t, v, lsSym(name, "method", "kotlin", "private"), Facts{}, ReasonKotlinConvention)
	}
	assertReason(t, v, lsSym("plus", "function", "kotlin", "private"), Facts{}, ReasonKotlinConvention)
}

// Everything else answers as the langspec voice: a private function named
// like no convention (`component` alone, `componentX`) is silent, so the
// soundness gate decides; a convention-named class is a type, not a call.
func TestKotlinVoiceOtherwiseAnswersAsLangspec(t *testing.T) {
	v := kotlinVoice{}
	if v.Lang() != "kotlin" {
		t.Fatalf("Lang = %q", v.Lang())
	}
	for _, name := range []string{"helper", "component", "componentX"} {
		if r := v.Inspect(lsSym(name, "method", "kotlin", "private"), Facts{}); r != nil {
			t.Errorf("%s: got %q, want silent", name, r.Code)
		}
	}
	assertReason(t, v, lsSym("get", "class", "kotlin", "private"), Facts{}, ReasonLangspecReflectiveType)
	assertReason(t, v, lsSym("place", "method", "kotlin", "public"), Facts{}, ReasonLangspecPublicNoFramework)
	annotated := Facts{LangspecAnnotatedNames: map[string]struct{}{"onEvent": {}}}
	assertReason(t, v, lsSym("onEvent", "method", "kotlin", "private"), annotated, ReasonLangspecAnnotated)
}
