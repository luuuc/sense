package conventions

import (
	"fmt"
	"path"
	"strings"
)

// isRustDeclared reports whether the symbol is declared in a Rust file.
func isRustDeclared(s symbolRow, filePathByID map[int64]string) bool {
	return strings.HasSuffix(filePathByID[s.fileID], ".rs")
}

// isRustTraitImpl reports whether an inherits-edge target is a Rust trait.
// Rust implements traits and nothing else (the resolver drops any other
// target), so the edge is an `impl Trait for Type`: the interface-contract
// row owns it, and the inheritance row would restate it as a base class.
func isRustTraitImpl(tgt symbolRow, filePathByID map[int64]string) bool {
	return tgt.kind == "interface" && isRustDeclared(tgt, filePathByID)
}

// rustHoldDescription words a Rust composition group. Function sources are
// Axum handlers taking the type as `State<T>`/`Extension<T>` (the only
// composes edge the Rust extractor writes from a function); type sources hold
// it in a struct field or enum variant.
func rustHoldDescription(count int, label, names, sourceKind string) string {
	if sourceKind == "function" {
		return fmt.Sprintf("%d handlers take %s as injected state (axum State/Extension) (%s)", count, label, names)
	}
	return fmt.Sprintf("%d structs and enums hold %s (%s)", count, label, names)
}

// detectRustInlineTests reports the usual Rust unit-test layout: a
// `mod tests` (under #[cfg(test)]) inside the source file it tests. The
// total is the Rust source files outside test trees.
func detectRustInlineTests(symbols []symbolRow, _ []edgeRow, _ map[int64]symbolRow, filePathByID map[int64]string) []Convention {
	withTests := map[int64]bool{}
	for _, s := range symbols {
		if s.kind == "module" && s.name == "tests" && strings.HasSuffix(filePathByID[s.fileID], ".rs") {
			withTests[s.fileID] = true
		}
	}
	var ex []Example
	total := 0
	for fid, fp := range filePathByID {
		if !strings.HasSuffix(fp, ".rs") || isTestFile(filePathByID, fid) {
			continue
		}
		total++
		if withTests[fid] {
			ex = append(ex, Example{Name: path.Base(fp), Path: fp})
		}
	}
	if len(ex) < minInstances {
		return nil
	}
	sortExamples(ex)
	return []Convention{{
		Category:    CategoryTesting,
		Description: fmt.Sprintf("Unit tests sit in an inline `mod tests` beside the code: %d of %d Rust source files (%s)", len(ex), total, topNames(ex)),
		Instances:   len(ex),
		Total:       total,
		Strength:    safeStrength(len(ex), total),
		Examples:    ex,
	}}
}
