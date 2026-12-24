package model_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/model"
)

func TestCompareWalkMatchesAWalk(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"foo.rb", "foo/bar.rb", "foo-a/x.rb", "foo/bar/x.rb", "foo_b.rb", "a.rb"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var walked []string
	if err := fs.WalkDir(os.DirFS(root), ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			walked = append(walked, p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if sorted := slices.SortedFunc(slices.Values(walked), model.CompareWalk); !slices.Equal(sorted, walked) {
		t.Errorf("sorted %v, walked %v", sorted, walked)
	}
}
