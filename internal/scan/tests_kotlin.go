package scan

import (
	"path/filepath"
	"strings"
)

// kotlinTestSets are the Gradle source sets that hold tests, and
// kotlinTestSuffixes the class-name endings a test file takes: JUnit's
// Test/Tests, Failsafe's IT, and Kotest's Spec.
var (
	kotlinTestSets     = map[string]bool{"test": true, "androidTest": true, "integrationTest": true}
	kotlinTestSuffixes = []string{"Tests", "Test", "IT", "Spec"}
)

// kotlinMirrorImpl pairs a Kotlin test with the file it tests the JVM way:
// `src/test/kotlin/pkg/FooTest.kt` mirrors `src/main/kotlin/pkg/Foo.kt`.
// Either side may sit under `kotlin/` or `java/` (Android keeps Kotlin under
// java/), so both main candidates come back; the caller keeps the one the
// index holds. A file outside a test source set, or with no test suffix,
// pairs with nothing.
func kotlinMirrorImpl(path string) []string {
	parts := strings.Split(filepath.ToSlash(path), "/")
	stem, ok := kotlinTestStem(parts[len(parts)-1])
	if !ok {
		return nil
	}
	for i := 0; i+3 < len(parts); i++ {
		if parts[i] != "src" || !kotlinTestSets[parts[i+1]] || (parts[i+2] != "kotlin" && parts[i+2] != "java") {
			continue
		}
		pkg := append(append([]string{}, parts[i+3:len(parts)-1]...), stem+".kt")
		var out []string
		for _, lang := range []string{"kotlin", "java"} {
			mirror := append(append(append([]string{}, parts[:i]...), "src", "main", lang), pkg...)
			out = append(out, filepath.FromSlash(strings.Join(mirror, "/")))
		}
		return out
	}
	return nil
}

// kotlinTestStem strips a test suffix from a .kt file name: OrderTest.kt is
// Order. A bare Test.kt names no subject.
func kotlinTestStem(base string) (string, bool) {
	name, ok := strings.CutSuffix(base, ".kt")
	if !ok {
		return "", false
	}
	for _, suffix := range kotlinTestSuffixes {
		if stem, ok := strings.CutSuffix(name, suffix); ok && stem != "" {
			return stem, true
		}
	}
	return "", false
}
