package scan_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/scan/scantest"
	"github.com/luuuc/sense/internal/sqlite"
)

// mainWithWorktree builds a one-commit git repo and a linked worktree of it,
// returning the main checkout's root and the worktree's root.
func mainWithWorktree(t *testing.T) (mainRoot, wtRoot string) {
	t.Helper()
	repo := scantest.NewRepo(t, nil)
	repo.WithGitHistory([]scantest.Commit{{
		Message: "init",
		Files: map[string]string{
			"a.go": "package a\n\nfunc Hello() {}\n",
			"b.go": "package a\n\nfunc World() { Hello() }\n",
		},
	}})
	wtRoot = filepath.Join(t.TempDir(), "wt")
	cmd := exec.Command("git", "worktree", "add", "-q", "--detach", wtRoot)
	cmd.Dir = repo.Root
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, out)
	}
	return repo.Root, wtRoot
}

func symbolCount(t *testing.T, root string) int {
	t.Helper()
	ctx := context.Background()
	a, err := sqlite.Open(ctx, filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatalf("open index: %v", err)
	}
	defer func() { _ = a.Close() }()
	var n int
	if err := a.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sense_symbols`).Scan(&n); err != nil {
		t.Fatalf("count symbols: %v", err)
	}
	return n
}

// The first scan in a linked worktree starts from a copy of the main
// checkout's index: nothing is re-parsed and no file reads as stale.
func TestFirstScanInWorktreeCopiesMainIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mainRoot, wt := mainWithWorktree(t)
	if _, err := scan.Run(ctx, quietOpts(mainRoot)); err != nil {
		t.Fatalf("scan main: %v", err)
	}

	res, err := scan.Run(ctx, quietOpts(wt))
	if err != nil {
		t.Fatalf("scan worktree: %v", err)
	}
	if res.Changed != 0 {
		t.Errorf("Changed = %d, want 0 (copied from main)", res.Changed)
	}
	if got, want := symbolCount(t, wt), symbolCount(t, mainRoot); got != want {
		t.Errorf("worktree symbols = %d, want main's %d", got, want)
	}
	if got := staleRows(t, wt); got != 0 {
		t.Errorf("stale = %d, want 0", got)
	}
}

// A file that differs on the worktree's branch is re-parsed; the rest of
// the copy is kept.
func TestFirstScanInWorktreeReparsesBranchChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mainRoot, wt := mainWithWorktree(t)
	if _, err := scan.Run(ctx, quietOpts(mainRoot)); err != nil {
		t.Fatalf("scan main: %v", err)
	}
	writeFile(t, filepath.Join(wt, "b.go"), "package a\n\nfunc World() {}\n\nfunc Branch() {}\n")

	res, err := scan.Run(ctx, quietOpts(wt))
	if err != nil {
		t.Fatalf("scan worktree: %v", err)
	}
	if res.Changed != 1 {
		t.Errorf("Changed = %d, want 1 (only b.go differs)", res.Changed)
	}
}

// With no index in the main checkout there is nothing to copy: the first
// scan builds the index from source, as before.
func TestFirstScanInWorktreeWithoutMainIndexScansFully(t *testing.T) {
	t.Parallel()
	_, wt := mainWithWorktree(t)
	res, err := scan.Run(context.Background(), quietOpts(wt))
	if err != nil {
		t.Fatalf("scan worktree: %v", err)
	}
	if res.Changed != 2 {
		t.Errorf("Changed = %d, want 2 (full scan)", res.Changed)
	}
}

// Nothing is copied over an index that already exists, nor outside a
// linked worktree (the main checkout itself, a folder that is not git).
func TestSeedFromMainWorktreeSkipsWhenNotApplicable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mainRoot, wt := mainWithWorktree(t)
	if _, err := scan.Run(ctx, quietOpts(mainRoot)); err != nil {
		t.Fatalf("scan main: %v", err)
	}
	if scan.SeedFromMainWorktree(ctx, mainRoot) {
		t.Error("seeded the main checkout from itself")
	}
	if scan.SeedFromMainWorktree(ctx, t.TempDir()) {
		t.Error("seeded a folder that is not a git worktree")
	}
	if !scan.SeedFromMainWorktree(ctx, wt) {
		t.Fatal("first seed of a fresh worktree should copy")
	}
	if scan.SeedFromMainWorktree(ctx, wt) {
		t.Error("seeded over an index that already exists")
	}
}

// A main index that cannot be read is not copied, and the failed copy
// leaves nothing behind that a later scan could mistake for an index.
func TestSeedFromMainWorktreeLeavesNothingOnFailedCopy(t *testing.T) {
	t.Parallel()
	mainRoot, wt := mainWithWorktree(t)
	writeFile(t, filepath.Join(mainRoot, ".sense", "index.db"), "not a database")

	if scan.SeedFromMainWorktree(context.Background(), wt) {
		t.Fatal("copied an unreadable index")
	}
	for _, name := range []string{"index.db", "index.db.seed"} {
		if _, err := os.Stat(filepath.Join(wt, ".sense", name)); err == nil {
			t.Errorf("%s left behind after a failed copy", name)
		}
	}
}

// When the worktree's .sense folder cannot be created (a file sits at that
// path), nothing is copied.
func TestSeedFromMainWorktreeSkipsWhenSenseDirBlocked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mainRoot, wt := mainWithWorktree(t)
	if _, err := scan.Run(ctx, quietOpts(mainRoot)); err != nil {
		t.Fatalf("scan main: %v", err)
	}
	writeFile(t, filepath.Join(wt, ".sense"), "a file, not a folder")
	if scan.SeedFromMainWorktree(ctx, wt) {
		t.Error("seeded although .sense is a file")
	}
}

// A first scan that started from a copy did not write every file itself, so
// it must not claim full cross-file linkage: a main index without the
// parent_linkage stamp hands a worktree index without it.
func TestFirstScanFromCopyDoesNotStampFullLinkage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mainRoot, wt := mainWithWorktree(t)
	if _, err := scan.Run(ctx, quietOpts(mainRoot)); err != nil {
		t.Fatalf("scan main: %v", err)
	}
	a, err := sqlite.Open(ctx, filepath.Join(mainRoot, ".sense", "index.db"))
	if err != nil {
		t.Fatalf("open main index: %v", err)
	}
	if err := a.DeleteMeta(ctx, "parent_linkage"); err != nil {
		t.Fatalf("drop stamp: %v", err)
	}
	_ = a.Close()

	if _, err := scan.Run(ctx, quietOpts(wt)); err != nil {
		t.Fatalf("scan worktree: %v", err)
	}
	b, err := sqlite.Open(ctx, filepath.Join(wt, ".sense", "index.db"))
	if err != nil {
		t.Fatalf("open worktree index: %v", err)
	}
	defer func() { _ = b.Close() }()
	if v, _ := b.ReadMeta(ctx, "parent_linkage"); v != "" {
		t.Errorf("parent_linkage = %q on a copied index, want it absent", v)
	}
}

// Sessions that start together in a fresh worktree end up with one whole copy:
// one of them makes it, the others wait for it.
func TestSeedFromMainWorktreeByManySessionsAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mainRoot, wt := mainWithWorktree(t)
	if _, err := scan.Run(ctx, quietOpts(mainRoot)); err != nil {
		t.Fatalf("scan main: %v", err)
	}
	var copies atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			<-start
			if scan.SeedFromMainWorktree(ctx, wt) {
				copies.Add(1)
			}
			if _, err := os.Stat(filepath.Join(wt, ".sense", "index.db")); err != nil {
				t.Errorf("a session went on without the copy: %v", err)
			}
		})
	}
	close(start)
	wg.Wait()
	if got := copies.Load(); got != 1 {
		t.Errorf("copied %d times, want 1", got)
	}
	if got, want := symbolCount(t, wt), symbolCount(t, mainRoot); got != want {
		t.Errorf("worktree symbols = %d, want main's %d", got, want)
	}
}

// Git prints the folders one per line, so a space in the path is part of it.
func TestSeedFromMainWorktreeWithSpaceInMainPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mainRoot, wt := mainWithWorktree(t)
	spaced := filepath.Join(t.TempDir(), "main checkout")
	if err := os.Rename(mainRoot, spaced); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "worktree", "repair")
	cmd.Dir = spaced
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree repair: %v\n%s", err, out)
	}
	if _, err := scan.Run(ctx, quietOpts(spaced)); err != nil {
		t.Fatalf("scan main: %v", err)
	}
	if !scan.SeedFromMainWorktree(ctx, wt) {
		t.Error("nothing copied from a main checkout with a space in its path")
	}
}

// Without the lock another session could be copying too, so nothing is copied.
func TestSeedFromMainWorktreeSkipsWithoutLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mainRoot, wt := mainWithWorktree(t)
	if _, err := scan.Run(ctx, quietOpts(mainRoot)); err != nil {
		t.Fatalf("scan main: %v", err)
	}
	if err := os.MkdirAll(scan.UpdateLock(filepath.Join(wt, ".sense")), 0o755); err != nil {
		t.Fatal(err)
	}
	if scan.SeedFromMainWorktree(ctx, wt) {
		t.Error("copied without the lock")
	}
}
