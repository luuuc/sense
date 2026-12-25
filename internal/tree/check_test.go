package tree

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/ignore"
)

// The files of these tests are all fresh, which settleTime would report over
// and over. TestAFreshFileIsReadAgain turns it back on.
func TestMain(m *testing.M) {
	settleTime = 0
	os.Exit(m.Run())
}

// project is a tree on disk, and the state of its last check.
type project struct {
	t     *testing.T
	dir   string
	state *State
	key   string
}

func newProject(t *testing.T, files ...string) *project {
	p := &project{t: t, dir: t.TempDir(), key: "k"}
	for _, f := range files {
		p.write(f, f)
	}
	return p
}

func (p *project) path(rel string) string { return filepath.Join(p.dir, rel) }

func (p *project) must(err error) {
	p.t.Helper()
	if err != nil {
		p.t.Fatal(err)
	}
}

func (p *project) write(rel, text string) {
	p.t.Helper()
	p.must(os.MkdirAll(filepath.Dir(p.path(rel)), 0o755))
	p.must(os.WriteFile(p.path(rel), []byte(text), 0o644))
}

func (p *project) options() Options {
	return Options{
		Key:    p.key,
		Source: func(rel string) bool { return strings.HasSuffix(rel, ".rb") },
		Matcher: func(bool) (Matcher, error) {
			return ignore.Build(p.dir, nil)
		},
	}
}

// check runs a check and keeps its state, after a trip through bytes.
func (p *project) check() (changed, removed []string) {
	p.t.Helper()
	diff, err := Check(p.dir, p.state, p.options())
	p.must(err)
	if diff == nil {
		return nil, nil
	}
	p.state, err = Decode(diff.State.Encode())
	p.must(err)
	slices.Sort(diff.Changed)
	slices.Sort(diff.Removed)
	return diff.Changed, diff.Removed
}

func (p *project) want(changed, removed []string) {
	p.t.Helper()
	gotChanged, gotRemoved := p.check()
	if !slices.Equal(gotChanged, changed) || !slices.Equal(gotRemoved, removed) {
		p.t.Errorf("changed %v, removed %v\nwant    %v,         %v", gotChanged, gotRemoved, changed, removed)
	}
	if again, gone := p.check(); len(again)+len(gone) > 0 {
		p.t.Errorf("a second check still reports %v, %v", again, gone)
	}
	// What the partial check keeps must be what a full one finds.
	full, err := Check(p.dir, nil, p.options())
	p.must(err)
	kept, found := p.state.Files(), full.State.Files()
	slices.Sort(kept)
	slices.Sort(found)
	if !slices.Equal(kept, found) {
		p.t.Errorf("state holds %v, the tree %v", kept, found)
	}
}

func TestCheckFindsWhatChanged(t *testing.T) {
	list := func(rels ...string) []string { return rels }
	for name, tc := range map[string]struct {
		edit             func(p *project)
		changed, removed []string
	}{
		"nothing":     {func(*project) {}, nil, nil},
		"edit":        {func(p *project) { p.write("a.rb", "new") }, list("a.rb"), nil},
		"new file":    {func(p *project) { p.write("m/new.rb", "") }, list("m/new.rb"), nil},
		"other files": {func(p *project) { p.write("m/new.txt", ""); p.write("m/x/y.txt", "") }, nil, nil},
		"new nested folders": {
			func(p *project) { p.write("x/y/z/new.rb", "") }, list("x/y/z/new.rb"), nil,
		},
		"delete": {func(p *project) { p.must(os.Remove(p.path("a.rb"))) }, nil, list("a.rb")},
		"delete a folder": {
			func(p *project) { p.must(os.RemoveAll(p.path("m"))) }, nil, list("m/b.rb", "m/deep/c.rb"),
		},
		"rename": {
			func(p *project) { p.must(os.Rename(p.path("a.rb"), p.path("z.rb"))) }, list("z.rb"), list("a.rb"),
		},
		"rename by case": {
			func(p *project) { p.must(os.Rename(p.path("a.rb"), p.path("A.rb"))) }, list("A.rb"), list("a.rb"),
		},
		"rename a folder by case": {
			func(p *project) { p.must(os.Rename(p.path("m/deep"), p.path("m/Deep"))) },
			list("m/Deep/c.rb"), list("m/deep/c.rb"),
		},
		"move a folder": {
			func(p *project) { p.must(os.Rename(p.path("m"), p.path("n"))) },
			list("n/b.rb", "n/deep/c.rb"), list("m/b.rb", "m/deep/c.rb"),
		},
		"replace by an older file of the same size": {
			func(p *project) {
				p.write("other.txt", "b.rb")
				old := time.Now().Add(-24 * time.Hour)
				p.must(os.Chtimes(p.path("other.txt"), old, old))
				p.must(os.Rename(p.path("other.txt"), p.path("a.rb")))
			}, list("a.rb"), nil,
		},
		"same size, date put back": {
			func(p *project) {
				info, err := os.Stat(p.path("a.rb"))
				p.must(err)
				p.write("a.rb", "b.rb")
				p.must(os.Chtimes(p.path("a.rb"), info.ModTime(), info.ModTime()))
			}, list("a.rb"), nil,
		},
		"file becomes a folder": {
			func(p *project) { p.must(os.Remove(p.path("a.rb"))); p.write("a.rb/in.rb", "") },
			list("a.rb/in.rb"), list("a.rb"),
		},
		"folder becomes a file": {
			func(p *project) {
				p.must(os.RemoveAll(p.path("m/deep")))
				p.write("m/deep", "")
				p.write("m/deep2.rb", "")
			},
			list("m/deep2.rb"), list("m/deep/c.rb"),
		},
		"folder becomes a link to it": {
			func(p *project) {
				p.must(os.Rename(p.path("m"), p.path(".m")))
				p.must(os.Symlink(".m", p.path("m")))
			}, nil, list("m/b.rb", "m/deep/c.rb"),
		},
		"file becomes a link": {
			func(p *project) {
				p.must(os.Remove(p.path("a.rb")))
				p.must(os.Symlink("m/b.rb", p.path("a.rb")))
			}, nil, list("a.rb"),
		},
		"hidden folder": {func(p *project) { p.write(".h/x.rb", "") }, nil, nil},
		"ignored new file": {
			func(p *project) { p.write("m/skip.rb", ""); p.write("vendor/v.rb", "") }, nil, nil,
		},
		"ignore more": {
			func(p *project) { p.write(".gitignore", "skip.rb\n/m/deep/\n") }, nil, list("m/deep/c.rb"),
		},
		"ignore less": {func(p *project) { p.write(".gitignore", "") }, list("skip.rb"), nil},
		"ignore file deleted": {
			func(p *project) { p.must(os.Remove(p.path(".gitignore"))) }, list("skip.rb"), nil,
		},
		"new nested ignore file": {
			func(p *project) { p.write("m/.gitignore", "b.rb\n") }, nil, list("m/b.rb"),
		},
		"new folder with an ignore file": {
			func(p *project) { p.write("n/.gitignore", "x.rb\n"); p.write("n/x.rb", ""); p.write("n/y.rb", "") },
			list("n/y.rb"), nil,
		},
		"new senseignore": {func(p *project) { p.write(".senseignore", "a.rb\n") }, nil, list("a.rb")},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProject(t, "a.rb", "m/b.rb", "m/deep/c.rb", "skip.rb")
			p.write(".gitignore", "skip.rb\n")
			p.check()
			tc.edit(p)
			p.want(tc.changed, tc.removed)
		})
	}
}

func TestFirstCheckListsEveryFile(t *testing.T) {
	p := newProject(t, "a.rb", "m/b.rb", "notes.txt")
	diff, err := Check(p.dir, nil, p.options())
	p.must(err)
	if !diff.Full || !slices.Equal(diff.Changed, []string{"a.rb", "m/b.rb"}) {
		t.Errorf("full %v, changed %v", diff.Full, diff.Changed)
	}
}

func TestAnotherKeyStartsOver(t *testing.T) {
	p := newProject(t, "a.rb")
	p.check()
	p.key = "one more language"
	p.want([]string{"a.rb"}, nil)
}

func TestDoubtedFilesAreReportedAgain(t *testing.T) {
	p := newProject(t, "a.rb", "b.rb")
	p.check()
	p.state.Doubt([]string{"b.rb"})
	p.want([]string{"b.rb"}, nil)
}

// A second write in the same tick of the clock leaves no trace in the dates, so
// a file that just changed is read again until its date is old enough.
func TestAFreshFileIsReadAgain(t *testing.T) {
	settleTime = time.Hour
	defer func() { settleTime = 0 }()
	p := newProject(t, "a.rb")
	p.check()
	if changed, _ := p.check(); !slices.Equal(changed, []string{"a.rb"}) {
		t.Errorf("changed %v, want a.rb again", changed)
	}
	settleTime = 0
	p.want([]string{"a.rb"}, nil)
}

// A clock far ahead of ours must not have every file read at every check.
func TestAFileFromTheFutureIsTrusted(t *testing.T) {
	start := time.Now()
	st := status{sig: 7, changed: start.Add(time.Hour).UnixNano()}
	if got := st.settled(start); got != 7 {
		t.Errorf("signature = %d, want it kept", got)
	}
}

func TestAFolderThatCannotBeOpenedIsEmpty(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root opens every folder")
	}
	p := newProject(t, "a.rb", "m/b.rb")
	p.check()
	p.must(os.Chmod(p.path("m"), 0))
	t.Cleanup(func() { _ = os.Chmod(p.path("m"), 0o755) })
	p.want(nil, []string{"m/b.rb"})
	p.must(os.Chmod(p.path("m"), 0o755))
	p.want([]string{"m/b.rb"}, nil)
}

func TestALostTreeIsAnErrorNotADeletion(t *testing.T) {
	p := newProject(t, "a.rb")
	p.check()
	p.must(os.RemoveAll(p.dir))
	for name, state := range map[string]*State{"known": p.state, "first": nil} {
		if diff, err := Check(p.dir, state, p.options()); err == nil {
			t.Errorf("%s: got %+v, want an error", name, diff)
		}
	}
}
