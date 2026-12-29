package ignore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildNestedGitignore(t *testing.T) {
	root := t.TempDir()

	// Root .gitignore ignores *.log
	writeTestFile(t, filepath.Join(root, ".gitignore"), "*.log\n")

	// sub/.gitignore ignores /local-only (anchored to sub/)
	sub := filepath.Join(root, "sub")
	_ = os.MkdirAll(sub, 0o755)
	writeTestFile(t, filepath.Join(sub, ".gitignore"), "/local-only\n*.tmp\n")

	// deeper nested: sub/deep/.gitignore
	deep := filepath.Join(sub, "deep")
	_ = os.MkdirAll(deep, 0o755)
	writeTestFile(t, filepath.Join(deep, ".gitignore"), "secret.txt\n")

	m, err := Build(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		path string
		want bool
	}{
		{"app.log", true},             // root .gitignore
		{"sub/app.log", true},         // root .gitignore applies everywhere
		{"sub/local-only", true},      // sub/.gitignore anchored with prefix
		{"local-only", false},         // not at root
		{"sub/foo.tmp", true},         // sub/.gitignore unanchored
		{"foo.tmp", false},            // sub/.gitignore doesn't apply at root
		{"sub/deep/secret.txt", true}, // deep/.gitignore
		{"secret.txt", false},         // deep/.gitignore doesn't apply at root
		{"sub/deep/other.txt", false}, // not ignored
	}
	for _, tt := range tests {
		if got := m.Match(tt.path, false); got != tt.want {
			t.Errorf("Match(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestBuildSenseignore(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, ".senseignore"), "vendor/\nfixtures/\n")

	m, err := Build(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	if !m.Match("vendor", true) {
		t.Error("vendor dir should be ignored via .senseignore")
	}
	if !m.Match("vendor/gems/foo.rb", false) {
		t.Error("vendor children should be ignored via .senseignore")
	}
	if !m.Match("fixtures", true) {
		t.Error("fixtures dir should be ignored via .senseignore")
	}
	if m.Match("src/main.go", false) {
		t.Error("src/main.go should not be ignored")
	}
}

func TestBuildExtraPatterns(t *testing.T) {
	root := t.TempDir()
	m, err := Build(root, []string{"node_modules/", "*.min.js"})
	if err != nil {
		t.Fatal(err)
	}

	if !m.Match("node_modules", true) {
		t.Error("node_modules should be ignored via extra patterns")
	}
	if !m.Match("node_modules/express/index.js", false) {
		t.Error("node_modules children should be ignored")
	}
	if !m.Match("dist/app.min.js", false) {
		t.Error("*.min.js should be ignored via extra patterns")
	}
}

func TestBuildDefaultPatterns(t *testing.T) {
	root := t.TempDir()

	m, err := Build(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	dirTests := []string{"vendor", "node_modules", "dist", "build"}
	for _, d := range dirTests {
		if !m.Match(d, true) {
			t.Errorf("%s dir should be ignored by defaults", d)
		}
		if !m.Match(d+"/lib/foo.rb", false) {
			t.Errorf("%s children should be ignored by defaults", d)
		}
	}

	fileTests := []struct {
		path string
		want bool
	}{
		{"app.min.js", true},
		{"app.bundle.js", true},
		{"theme.min.css", true},
		{"app.js", false},
		{"main.go", false},
	}
	for _, tt := range fileTests {
		if got := m.Match(tt.path, false); got != tt.want {
			t.Errorf("Match(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestBuildDefaultNegation(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, ".senseignore"), "!vendor/\n")

	m, err := Build(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	if m.Match("vendor", true) {
		t.Error("vendor dir should be un-ignored via .senseignore negation")
	}
	if m.Match("vendor/lib/foo.rb", false) {
		t.Error("vendor children should be un-ignored via .senseignore negation")
	}
}

func TestBuildSkipsSenseDir(t *testing.T) {
	root := t.TempDir()
	senseDir := filepath.Join(root, ".sense")
	_ = os.MkdirAll(senseDir, 0o755)
	writeTestFile(t, filepath.Join(senseDir, ".gitignore"), "*.go\n")

	m, err := Build(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	// .sense/.gitignore should NOT have been loaded
	if m.Match("main.go", false) {
		t.Error(".sense/.gitignore should not have been loaded")
	}
}

// Build must not descend where the scanner never goes: dot folders (.git, a
// worktree under .claude/worktrees) and folders already ignored
// (node_modules). Walking them costs seconds on busy repos and adds nothing.
func TestBuildSkipsDotAndIgnoredDirs(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, ".gitignore"), "gen/\n")
	writeTestFile(t, filepath.Join(root, "src", ".gitignore"), "*.tmp\n")
	writeTestFile(t, filepath.Join(root, ".git", "info", ".gitignore"), "*.a\n")
	writeTestFile(t, filepath.Join(root, ".claude", "worktrees", "w1", ".gitignore"), "*.b\n")
	writeTestFile(t, filepath.Join(root, "node_modules", "pkg", ".gitignore"), "*.c\n")
	writeTestFile(t, filepath.Join(root, "gen", ".gitignore"), "!*.go\n")

	m, err := Build(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	var loaded []string
	for _, r := range m.rules[len(defaultPatterns):] {
		loaded = append(loaded, r.scopeDir+":"+r.pattern)
	}
	want := []string{":gen", "src:*.tmp"}
	if strings.Join(loaded, ",") != strings.Join(want, ",") {
		t.Errorf("loaded rules = %v, want %v", loaded, want)
	}

	// git cannot re-include a file whose parent folder is excluded.
	if !m.Match("gen/a.go", false) {
		t.Error("gen/.gitignore must not re-include files under an ignored gen/")
	}
}

// An unreadable .gitignore where the scanner never goes (a dependency tree,
// git's own folder) must not fail the build: it is never read.
func TestBuildIgnoresUnreadableGitignoreInSkippedDirs(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("running as root — permission test won't work")
	}
	root := t.TempDir()
	for _, p := range []string{"node_modules/pkg/.gitignore", ".git/info/.gitignore"} {
		gi := filepath.Join(root, p)
		writeTestFile(t, gi, "*.log\n")
		if err := os.Chmod(gi, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(gi, 0o644) })
	}

	if _, err := Build(root, nil); err != nil {
		t.Fatalf("unreadable .gitignore in a skipped folder failed Build: %v", err)
	}
}

func TestBuildUnreadableGitignore(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("running as root — permission test won't work")
	}
	root := t.TempDir()
	gi := filepath.Join(root, ".gitignore")
	writeTestFile(t, gi, "*.log\n")
	_ = os.Chmod(gi, 0o000)
	t.Cleanup(func() { _ = os.Chmod(gi, 0o644) })

	_, err := Build(root, nil)
	// AddFromFile returns an error for unreadable files, which propagates
	if err == nil {
		t.Error("expected error from unreadable .gitignore")
	}
}

func TestBuildUnreadableSenseignore(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("running as root — permission test won't work")
	}
	root := t.TempDir()
	si := filepath.Join(root, ".senseignore")
	writeTestFile(t, si, "vendor/\n")
	_ = os.Chmod(si, 0o000)
	t.Cleanup(func() { _ = os.Chmod(si, 0o644) })

	_, err := Build(root, nil)
	// AddFromFile returns an error for unreadable files, which propagates
	if err == nil {
		t.Error("expected error from unreadable .senseignore")
	}
}

func TestBuildSkipsUnreadableDir(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("running as root — permission test won't work")
	}
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, ".gitignore"), "*.log\n")
	bad := filepath.Join(root, "bad")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	// Execute but no read: path resolution still works (so the ENOENT open of
	// bad/.gitignore is a no-op), but ReadDir fails, making WalkDir invoke the
	// callback a second time with a non-nil walk error. Build must skip it.
	if err := os.Chmod(bad, 0o111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bad, 0o755) })

	m, err := Build(root, nil)
	if err != nil {
		t.Fatalf("Build should tolerate an unreadable dir: %v", err)
	}
	if !m.Match("app.log", false) {
		t.Error("root .gitignore should still apply despite unreadable subdir")
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBuildSkipsAClosedFolder(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root opens every folder")
	}
	root := t.TempDir()
	closed := filepath.Join(root, "data")
	if err := os.Mkdir(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o755) })
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("*.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := Build(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Match("a.log", false) {
		t.Error("the rules of the root are lost")
	}
}

// Match skips the rules of a nested .gitignore for a path outside its folder.
// It must answer as it would by asking every rule, for every path of the tree.
func TestSkippingANestedFilesRulesChangesNoAnswer(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".gitignore":            "*.log\n/out/\n!keep.log\ntmp\n",
		"app/.gitignore":        "/gen/\n*.tmp\n!app.tmp\ncache/\ndocs/*.md\n",
		"app/web/.gitignore":    "!*.log\nbundle.js\n",
		"lib[1]/.gitignore":     "/gen/\n*.o\n",
		"appendix/.gitignore":   "",
		".senseignore":          "app/web/skip/\n",
		"keep.log":              "",
		"a.log":                 "",
		"out/x.go":              "",
		"tmp/x.go":              "",
		"app/gen/x.go":          "",
		"app/a.tmp":             "",
		"app/app.tmp":           "",
		"app/cache/x.go":        "",
		"app/docs/a.md":         "",
		"app/docs/deep/a.md":    "",
		"app/web/a.log":         "",
		"app/web/bundle.js":     "",
		"app/web/skip/x.go":     "",
		"app/web/gen/x.go":      "",
		"appendix/gen/x.go":     "",
		"appendix/a.tmp":        "",
		"appendix/bundle.js":    "",
		"lib[1]/gen/x.go":       "",
		"lib[1]/a.o":            "",
		"lib1/gen/x.go":         "",
		"lib1/a.o":              "",
		"other/app/gen/x.go":    "",
		"other/app/a.tmp":       "",
		"other/web/bundle.js":   "",
		"other/cache/x.go":      "",
		"other/tmp/x.go":        "",
		"other/docs/a.md":       "",
		"other/app/docs/a.md":   "",
		"other/app/web/a.log":   "",
		"other/app/web/b.js":    "",
		"other/app/cache/x.go":  "",
		"other/lib[1]/a.o":      "",
		"other/lib[1]/gen/x.go": "",
	}
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := Build(root, []string{"extra/"})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.spans) < 3 {
		t.Fatalf("spans = %+v, want one for each nested .gitignore with rules", m.spans)
	}
	every := &Matcher{rules: m.rules}
	ignored := 0
	for rel := range files {
		for path := rel; path != "."; path = filepath.Dir(path) {
			for _, isDir := range []bool{false, true} {
				got, want := m.Match(path, isDir), every.Match(path, isDir)
				if got != want {
					t.Errorf("Match(%q, dir %v) = %v, every rule in turn says %v", path, isDir, got, want)
				}
				if want {
					ignored++
				}
			}
		}
	}
	if ignored < 20 {
		t.Errorf("test setup: only %d ignored paths", ignored)
	}
}
