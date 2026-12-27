package resolve_test

import (
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

// Lombok writes Edge.setRoutingKey at compile time, so the index has the
// type and not the method. The one setRoutingKey it does have belongs to
// another class: a guess, kept under blast's floor. A method the type
// inherits is no guess.
func TestJavaMethodItsTypeLacksIsAGuess(t *testing.T) {
	file := map[string]int64{"Edge": 1, "Integration": 2, "Base": 4, "Client": 6}
	java := func(id int64, qualified string, kind model.SymbolKind) model.SymbolRef {
		return model.SymbolRef{ID: id, Qualified: qualified, Kind: kind, FileID: file[strings.Split(qualified, ".")[0]], Path: strings.Split(qualified, ".")[0] + ".java", Language: "java"}
	}
	ix := resolve.NewIndex([]model.SymbolRef{
		java(1, "Edge", model.KindClass),
		java(2, "Integration", model.KindClass),
		java(3, "Integration.setRoutingKey", model.KindMethod),
		java(4, "Base", model.KindClass),
		java(5, "Base.getId", model.KindMethod),
		java(6, "Client.create", model.KindMethod),
	})
	ix.AddJavaParent(1, 4)
	ix.AddJavaParent(1, 99) // not a Java class

	for _, tc := range []struct {
		target string
		id     int64
		conf   float64
	}{
		{"Edge.setRoutingKey", 3, extract.ConfidenceNameCollision},
		{"Edge.getId", 5, extract.ConfidenceStatic},
		{"Integration.setRoutingKey", 3, extract.ConfidenceStatic},
	} {
		got, ok := ix.Resolve(resolve.Request{
			Target: tc.target, Kind: model.EdgeCalls, SourceFileID: 6,
			SourceQualified: "Client.create", SourceParentQualified: "Client",
			BaseConfidence: extract.ConfidenceStatic,
		})
		if !ok || got.SymbolID != tc.id || got.Confidence != tc.conf {
			t.Errorf("%s = %+v (bound %v), want symbol %d at %v", tc.target, got, ok, tc.id, tc.conf)
		}
	}
}

// A type a Java file writes is a JVM type: never the TypeScript class of the
// same name in the web client, and the Kotlin one only when Java has none.
// Production code does not hold a type a test declares.
func TestJavaDeclaredTypesStayOnTheJVM(t *testing.T) {
	ref := func(id int64, name, path, language string) model.SymbolRef {
		return model.SymbolRef{ID: id, Qualified: name, Kind: model.KindClass, FileID: id, Path: path, Language: language}
	}
	ix := resolve.NewIndex([]model.SymbolRef{
		ref(1, "Logger", "src/logger.ts", "typescript"),
		ref(2, "AssetService", "src/asset.ts", "typescript"),
		ref(3, "AssetService", "src/main/java/AssetService.java", "java"),
		ref(4, "Clock", "src/main/kotlin/Clock.kt", "kotlin"),
		ref(5, "Fake", "src/test/java/FakeTest.java", "java"),
		ref(6, "App", "src/main/java/App.java", "java"),
	})
	for name, want := range map[string]int64{"Logger": 0, "AssetService": 3, "Clock": 4, "Fake": 0} {
		for _, kind := range []model.EdgeKind{model.EdgeComposes, model.EdgeInherits} {
			got, _ := ix.Resolve(resolve.Request{
				Target: name, Kind: kind, SourceFileID: 6, SourceQualified: "App",
				BaseConfidence: extract.ConfidenceStatic,
			})
			if got.SymbolID != want || (want != 0 && got.Confidence != extract.ConfidenceStatic) {
				t.Errorf("%s %s = %+v, want symbol %d for certain", kind, name, got, want)
			}
		}
	}
}
