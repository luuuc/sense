package freshen_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/freshen"
)

func TestAnIndexIsInSessionUntilTheLastOneEnds(t *testing.T) {
	root := t.TempDir()
	if _, err := freshen.HoldSession(root); err == nil {
		t.Error("a session without a .sense folder should fail")
	}
	if err := os.Mkdir(filepath.Join(root, ".sense"), 0o755); err != nil {
		t.Fatal(err)
	}
	check := func(when string, want bool) {
		t.Helper()
		if got := freshen.InSession(root); got != want {
			t.Errorf("%s: in session = %v, want %v", when, got, want)
		}
	}
	check("before any", false)
	if entries, _ := os.ReadDir(filepath.Join(root, ".sense")); len(entries) > 0 {
		t.Errorf("asking left %v behind", entries)
	}
	first, err := freshen.HoldSession(root)
	if err != nil {
		t.Fatal(err)
	}
	second, err := freshen.HoldSession(root)
	if err != nil {
		t.Fatal(err)
	}
	check("with two", true)
	first()
	check("with one left", true)
	second()
	check("after both", false)
}
