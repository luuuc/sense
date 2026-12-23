package model

import "strings"

// InSwiftTestTarget reports whether a Swift file is test code. A test target
// keeps its mocks and helpers beside its tests, in a directory named for it
// (`ShopTests/Mocks/MockStore.swift`), or the file itself is so named.
func InSwiftTestTarget(file string) bool {
	name, ok := strings.CutSuffix(file, ".swift")
	if !ok {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasSuffix(part, "Tests") {
			return true
		}
	}
	return false
}
