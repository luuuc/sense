package ignore

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Build walks root to discover .gitignore files at every directory level,
// loads the root .senseignore, and layers the given extra patterns on top.
// The result is a single Matcher that respects nested .gitignore rules the
// same way git does: a .gitignore in sub/dir/ applies to paths under sub/dir/.
func Build(root string, extra []string) (*Matcher, error) {
	m := New(defaultPatterns...)

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil // best-effort: skip unreadable dirs
		}
		if !d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		// Skip where the scanner never goes: dot folders (.git, .sense, a
		// worktree under .claude/) and folders the rules so far ignore. git
		// does not read .gitignore files there either.
		if path != root && (strings.HasPrefix(d.Name(), ".") || m.Match(rel, true)) {
			return fs.SkipDir
		}

		gi := filepath.Join(path, ".gitignore")
		prefix := ""
		if rel != "." {
			prefix = filepath.ToSlash(rel)
		}
		if err := m.AddFromFile(gi, prefix); err != nil {
			if _, serr := os.Stat(gi); errors.Is(serr, fs.ErrPermission) {
				return fs.SkipDir // the folder itself is closed to us
			}
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// .senseignore at root — same syntax, additional layer.
	if err := m.AddFromFile(filepath.Join(root, ".senseignore"), ""); err != nil {
		return nil, err
	}

	// Config-level patterns go last so they override everything.
	m.Add(extra...)

	return m, nil
}
