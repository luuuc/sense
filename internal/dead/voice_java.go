package dead

import "strings"

// javaVoice answers as the langspec voice does, and raises a hand for the
// private methods something outside the Java code calls by name: the JVM when
// it reads or writes an object, and Spring, whose XML may give a bean's
// `init-method`. Sense does not read that XML.
type javaVoice struct{}

func (javaVoice) Lang() string { return "java" }

func (javaVoice) Inspect(s Symbol, f Facts) *Reason {
	if r := (langspecVoice{lang: "java"}).Inspect(s, f); r != nil {
		return r
	}
	if jvmSerialization[s.Name] || isJavaLifecycleShape(s) {
		return reasonPtr(ReasonJavaCalledByName)
	}
	return nil
}

// jvmSerialization are the private methods the JVM's serialization calls by
// name, in Java and in Kotlin.
var jvmSerialization = map[string]bool{
	"readObject": true, "writeObject": true, "readObjectNoData": true,
	"readResolve": true, "writeReplace": true,
}

// isJavaLifecycleShape reports whether s takes and returns nothing, as a method
// Spring's XML names does. A declaration whose first line stops before the name
// does not say, and counts as one.
func isJavaLifecycleShape(s Symbol) bool {
	declaration := strings.Join(strings.Fields(s.Snippet), "")
	return strings.HasSuffix(declaration, "void") || strings.Contains(declaration, "void"+s.Name+"()")
}

func init() {
	registerReasons(map[string]reasonSpec{
		ReasonJavaCalledByName: {
			priority: 30,
			hint:     "private method that the JVM (readObject, writeReplace) or a Spring XML file (init-method, destroy-method) may call by its name — search the XML files for the name before removing",
			verify:   "No Java code calls this method, but its name or its shape (no argument, no result) is one that JVM serialization or a bean's init-method or destroy-method in Spring XML calls by name. Grep every file for the name, XML included, before removing.",
		},
	})
}
