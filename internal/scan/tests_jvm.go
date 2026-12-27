package scan

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/extract/java"
)

// jvmTestSets are the Maven and Gradle source sets that hold tests, and
// jvmTestSuffixes the class-name endings a test file takes: JUnit's
// Test/Tests, Failsafe's IT, Spock's and Kotest's Spec, and the long form of an
// integration test.
var (
	jvmTestSets     = map[string]bool{"test": true, "androidTest": true, "integrationTest": true}
	jvmTestSuffixes = []string{"Tests", "Test", "IT", "Spec", "IntegrationTest"}
)

// jvmMirrorImpl pairs a Java or Kotlin test with the file it tests:
// `src/test/java/pkg/FooTest.java` mirrors `src/main/java/pkg/Foo.java`. The
// subject may be in the other language, and under either directory (Android
// keeps Kotlin under java/), so every main candidate comes back; the caller
// keeps the one the index holds. A file outside a test source set, or not named
// like a test, pairs with nothing.
func jvmMirrorImpl(path string) []string {
	parts := strings.Split(filepath.ToSlash(path), "/")
	subjects := jvmSubjects(parts[len(parts)-1])
	for i := 0; i+3 < len(parts); i++ {
		if parts[i] != "src" || !jvmTestSets[parts[i+1]] || (parts[i+2] != "kotlin" && parts[i+2] != "java") {
			continue
		}
		var out []string
		for _, subject := range subjects {
			for _, dir := range []string{"kotlin", "java"} {
				for _, ext := range []string{".kt", ".java"} {
					main := slices.Concat(parts[:i], []string{"src", "main", dir}, parts[i+3:len(parts)-1], []string{subject + ext})
					out = append(out, filepath.FromSlash(strings.Join(main, "/")))
				}
			}
		}
		return out
	}
	return nil
}

// jvmSubjects lists the classes a test file may be named after. OrderTest is
// Order's; OrderIntegrationTest is Order's, or OrderIntegration's. TestOrder is
// Order's in Java, JUnit's older naming; in Kotlin it is mostly a fake. A bare
// Test names no subject.
func jvmSubjects(base string) []string {
	ext := filepath.Ext(base)
	if ext != ".java" && ext != ".kt" {
		return nil
	}
	name := strings.TrimSuffix(base, ext)
	var out []string
	for _, suffix := range jvmTestSuffixes {
		if subject, ok := strings.CutSuffix(name, suffix); ok && subject != "" {
			out = append(out, subject)
		}
	}
	if subject, ok := strings.CutPrefix(name, "Test"); ok && ext == ".java" && java.IsTypeName(subject) {
		out = append(out, subject)
	}
	return out
}
