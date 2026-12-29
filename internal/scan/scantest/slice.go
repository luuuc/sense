package scantest

import (
	"bytes"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// CopyRegisterSlice copies a small real part of Sense into to: the package
// internal/extract and every file that calls extract.Register, one per
// language, each with its own test file. Tests that ask about Register get its
// real callers from part of the repo, not all of it.
func CopyRegisterSlice(t *testing.T, to string) {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	repo := os.DirFS(filepath.Join(filepath.Dir(here), "..", "..", ".."))
	const from = "internal/extract"
	err := fs.WalkDir(repo, from, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return err
		}
		text, err := fs.ReadFile(repo, name)
		if err != nil {
			return err
		}
		if path.Dir(name) != from && !bytes.Contains(text, []byte("extract.Register(")) {
			return nil
		}
		if err := copyInto(to, name, text); err != nil {
			return err
		}
		// Its test file, when it has one: only tests reach an init function,
		// so they are the callers of the callers.
		test := strings.TrimSuffix(name, ".go") + "_test.go"
		if text, err := fs.ReadFile(repo, test); err == nil {
			return copyInto(to, test, text)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("copy the slice: %v", err)
	}
}

func copyInto(to, name string, text []byte) error {
	file := filepath.Join(to, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, text, 0o600)
}
