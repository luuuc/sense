package mcpserver

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/scan/scantest"
	"github.com/luuuc/sense/internal/sqlite"
)

// An agent started in a fresh git worktree, with no index there yet, gets
// the main checkout's index at once instead of "being built", and the
// background scan leaves no file reading as stale.
func TestServerInFreshWorktreeServesMainIndexAtOnce(t *testing.T) {
	hermeticEnv(t)
	repo := scantest.NewRepo(t, nil)
	repo.WithGitHistory([]scantest.Commit{{
		Message: "init",
		Files:   map[string]string{"main.go": "package main\n\nfunc Hello() {}\n\nfunc main() { Hello() }\n"},
	}})
	_, a := repo.Scan(scan.Options{})
	_ = a.Close()

	wt := filepath.Join(t.TempDir(), "wt")
	cmd := exec.Command("git", "worktree", "add", "-q", "--detach", wt)
	cmd.Dir = repo.Root
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, out)
	}

	s, cleanup, err := startServer(RunOptions{Dir: wt}, defaultDeps())
	if err != nil {
		t.Fatalf("startServer in worktree: %v", err)
	}
	c := connect(t, s)
	res := call(t, c, "sense_graph", map[string]any{"symbol": "Hello"})
	if res.IsError || !strings.Contains(resultText(t, res), "Hello") {
		t.Fatalf("IsError=%v text=%q, want Hello's graph from the copied index", res.IsError, resultText(t, res))
	}
	defer cleanup()

	// The background scan clears the copy's stale mark on main.go.
	deadline := time.Now().Add(10 * time.Second)
	for stale(t, wt, "main.go") {
		if time.Now().After(deadline) {
			t.Fatal("main.go still stale 10s after start: the background scan never restamped it")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// stale reports whether rel's mtime is newer than its indexed_at in root's index.
func stale(t *testing.T, root, rel string) bool {
	t.Helper()
	idx, err := sqlite.Open(context.Background(), filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatalf("open worktree index: %v", err)
	}
	defer func() { _ = idx.Close() }()
	var at string
	if err := idx.DB().QueryRow(`SELECT indexed_at FROM sense_files WHERE path = ?`, rel).Scan(&at); err != nil {
		t.Fatalf("read indexed_at: %v", err)
	}
	stamp, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		t.Fatalf("parse indexed_at: %v", err)
	}
	info, err := os.Stat(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime().After(stamp)
}
