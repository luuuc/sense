package model

import "testing"

func TestInSwiftTestTarget(t *testing.T) {
	for file, want := range map[string]bool{
		"ShopTests/Mocks/MockStore.swift": true, "Shop/CartTests.swift": true, "Tests/ShopTests/A.swift": true,
		"Shop/Cart.swift": false, "UITestsFoundation/Screen.swift": false, "ShopTests/helper.rb": false,
	} {
		if got := InSwiftTestTarget(file); got != want {
			t.Errorf("InSwiftTestTarget(%q) = %v, want %v", file, got, want)
		}
	}
}
