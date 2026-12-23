package conventions

import (
	"fmt"
	"strings"

	"github.com/luuuc/sense/internal/model"
)

// isSwiftDeclared reports whether the symbol is declared in a Swift file.
func isSwiftDeclared(s symbolRow, filePathByID map[int64]string) bool {
	return strings.HasSuffix(filePathByID[s.fileID], ".swift")
}

func isSwiftProtocol(s symbolRow, filePathByID map[int64]string) bool {
	return s.kind == "interface" && isSwiftDeclared(s, filePathByID)
}

// isSwiftContractRow reports whether an inherits edge is a struct or class
// adopting a protocol, which the interface-contract row lists. That row leaves
// out enums and protocols, so those stay with the inheritance detector.
func isSwiftContractRow(src, tgt symbolRow, filePathByID map[int64]string) bool {
	return src.kind == "class" && isSwiftProtocol(tgt, filePathByID)
}

// swiftConformanceDescription words the adopters of a protocol that the
// interface-contract row leaves out.
func swiftConformanceDescription(count int, label, names, sourceKind string) string {
	if sourceKind == "interface" {
		return fmt.Sprintf("%d protocols refine %s (%s)", count, label, names)
	}
	return fmt.Sprintf("%d types conform to %s (%s)", count, label, names)
}

// swiftHoldDescription words a Swift composition group: the extractor writes
// the edge for a stored property, whether set by the type or read from the
// SwiftUI environment, and for an enum case's payload.
func swiftHoldDescription(count int, label, names, sourceKind string) string {
	holders := "structs and classes"
	switch sourceKind {
	case "type":
		holders = "types" // enums, and the odd typealias
	case "interface":
		holders = "protocols"
	}
	return fmt.Sprintf("%d %s hold %s (%s)", count, holders, label, names)
}

// detectSwiftUIViews reports how much of a Swift codebase is SwiftUI: the
// types that declare a `body`, against every struct and class.
func detectSwiftUIViews(symbols []symbolRow, _ []edgeRow, symbolByID map[int64]symbolRow, filePathByID map[int64]string) []Convention {
	var views []Example
	seen := map[int64]bool{}
	total := 0
	for _, s := range symbols {
		if !isSwiftDeclared(s, filePathByID) || isTestFile(filePathByID, s.fileID) {
			continue
		}
		if s.kind == "class" {
			total++
		}
		if s.kind != "method" || s.name != model.SwiftUIViewBody || s.parentID == nil || seen[*s.parentID] {
			continue
		}
		seen[*s.parentID] = true
		if view, ok := symbolByID[*s.parentID]; ok && view.kind == "class" {
			views = append(views, Example{Name: view.name, Path: filePathByID[view.fileID]})
		}
	}
	if len(views) < minInstances {
		return nil
	}
	sortExamples(views)
	return []Convention{{
		Category:    CategoryFramework,
		Description: fmt.Sprintf("SwiftUI: %d of %d structs and classes declare a `body` (%s)", len(views), total, topNames(views)),
		Instances:   len(views),
		Total:       total,
		Strength:    safeStrength(len(views), total),
		Examples:    views,
	}}
}
