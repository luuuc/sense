package conventions

import (
	"fmt"
	"path/filepath"
)

// isTSDeclared reports whether s is declared in a TypeScript or JavaScript
// file.
func isTSDeclared(s symbolRow, filePathByID map[int64]string) bool {
	switch filepath.Ext(filePathByID[s.fileID]) {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
		return true
	}
	return false
}

// isTSHolding reports whether a composition group is TypeScript classes holding
// a type: the extractor's holder edges come from constructor parameter
// properties and typed fields (Nest DI is the common case), so the class
// depends on the type and nothing is mixed in. An intersection type
// (`type P = A & B`) keeps the mixin wording, which is what it is.
func isTSHolding(target symbolRow, sourceKind string, filePathByID map[int64]string) bool {
	return sourceKind == "class" && isTSDeclared(target, filePathByID)
}

// tsHoldDescription says "classes" because isTSHolding admits only classes.
func tsHoldDescription(count int, label, names string) string {
	return fmt.Sprintf("%d classes depend on %s (constructor-injected or a typed field) (%s)", count, label, names)
}
