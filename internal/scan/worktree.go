package scan

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/luuuc/sense/internal/flock"
)

// SeedFromMainWorktree gives a linked git worktree that has no index yet a
// copy of its main checkout's index, so the first scan there re-parses only
// what differs on the worktree's branch instead of the whole repo, and
// embeddings carry over. It reports whether it copied. Anything unexpected
// (not a linked worktree, a bare repo, no index in the main checkout, a
// failed copy) copies nothing, and the caller builds the index as before.
// The main checkout's index is only read, never written.
func SeedFromMainWorktree(ctx context.Context, root string) bool {
	dst := filepath.Join(root, ".sense", "index.db")
	if _, err := os.Stat(dst); err == nil {
		return false
	}
	mainRoot := mainWorktreeRoot(ctx, root)
	if mainRoot == "" {
		return false
	}
	src := filepath.Join(mainRoot, ".sense", "index.db")
	if _, err := os.Stat(src); err != nil {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false
	}
	release, err := flock.Exclusive(ctx, UpdateLock(filepath.Dir(dst)))
	if err != nil {
		return false
	}
	defer release()
	if _, err := os.Stat(dst); err == nil {
		return false // another session copied it meanwhile
	}
	return copyIndex(ctx, src, dst) == nil
}

// startsFromCopy is SeedFromMainWorktree for a first scan. It also reports a
// copy that another session made meanwhile.
func startsFromCopy(ctx context.Context, root string) bool {
	if SeedFromMainWorktree(ctx, root) {
		return true
	}
	_, err := os.Stat(filepath.Join(root, ".sense", "index.db"))
	return err == nil
}

// mainWorktreeRoot returns the main checkout's root when root is a linked
// worktree, or "" otherwise. A linked worktree's git dir differs from the
// common git dir it shares with the main checkout; when the common dir is
// a standard .git directory, its parent is the main checkout.
func mainWorktreeRoot(ctx context.Context, root string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse",
		"--path-format=absolute", "--git-common-dir", "--git-dir").Output()
	if err != nil {
		return ""
	}
	dirs := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(dirs) != 2 || dirs[0] == dirs[1] || filepath.Base(dirs[0]) != ".git" {
		return ""
	}
	return filepath.Dir(dirs[0])
}

// copyIndex snapshots src into dst with VACUUM INTO, which reads src in one
// consistent transaction even while a session updates it. It writes a
// temporary file and renames it into place, so a failure never leaves a
// partial index.db behind.
func copyIndex(ctx context.Context, src, dst string) error {
	// sql.Open only fails for an unregistered driver; errors surface on use.
	db, _ := sql.Open("sqlite", "file:"+src+"?mode=ro")
	defer func() { _ = db.Close() }()

	tmp := dst + ".seed"
	_ = os.Remove(tmp)
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
