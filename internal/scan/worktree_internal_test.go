package scan

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A first scan that finds the copy of another session did not write every file
// itself, so it must know that it starts from a copy.
func TestFirstScanKnowsTheCopyOfAnotherSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	if startsFromCopy(ctx, root) {
		t.Error("a folder without an index starts from a copy")
	}
	if err := os.Mkdir(filepath.Join(root, ".sense"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".sense", "index.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !startsFromCopy(ctx, root) {
		t.Error("the copy of another session is taken for an index built from scratch")
	}
}
