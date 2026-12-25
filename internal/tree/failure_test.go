package tree

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestReadTellsAMissingFileFromAFailingDisk(t *testing.T) {
	for err, missing := range map[error]bool{
		syscall.ENOENT: true, syscall.ENOTDIR: true, syscall.EACCES: true,
		syscall.EIO: false, syscall.ESTALE: false,
	} {
		st, got := read("x", func(string, *syscall.Stat_t) error { return err })
		if (got == nil) != missing || st.kind != 0 {
			t.Errorf("%v: status %+v, error %v", err, st, got)
		}
	}
}

func TestReadTriesAgainWhenInterrupted(t *testing.T) {
	calls := 0
	_, err := read("x", func(string, *syscall.Stat_t) error {
		if calls++; calls < 3 {
			return syscall.EINTR
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Errorf("%d calls, error %v", calls, err)
	}
}

func TestSweepReportsAFailure(t *testing.T) {
	disk := errors.New("disk")
	_, err := sweep("/", make([]entry, 9), func(string) (status, error) { return status{}, disk })
	if !errors.Is(err, disk) {
		t.Errorf("error = %v", err)
	}
}

func TestDecodeRefusesDamage(t *testing.T) {
	p := newProject(t, "a.rb", ".gitignore")
	p.check()
	b := p.state.Encode()
	for n := range len(b) {
		if _, err := Decode(b[:n]); err == nil {
			t.Fatalf("the first %d of %d bytes decode", n, len(b))
		}
	}
	if _, err := Decode(append(b, 0)); err == nil {
		t.Error("a trailing byte decodes")
	}
}

// Rules that cannot be read fail the check, whichever way it needs them.
func TestAMatcherFailureStopsTheCheck(t *testing.T) {
	broken := errors.New("broken config")
	p := newProject(t, "a.rb")
	opts := p.options()
	opts.Matcher = func(bool) (Matcher, error) { return nil, broken }
	if _, err := Check(p.dir, nil, opts); !errors.Is(err, broken) {
		t.Errorf("first check: %v", err)
	}
	p.check()
	p.write("b.rb", "")
	if _, err := Check(p.dir, p.state, opts); !errors.Is(err, broken) {
		t.Errorf("next check: %v", err)
	}
}

// A path too long for the system is an error that is not a missing file, so it
// stands in for a failing disk in every read of a check.
func TestAReadFailureStopsTheCheck(t *testing.T) {
	long := strings.Repeat("x", 2000)
	p := newProject(t, "a.rb")
	p.check()
	for name, add := range map[string]func(s *State){
		"folder": func(s *State) { s.dirs = append(s.dirs, entry{long, 2}) },
		"rule":   func(s *State) { s.rules = append(s.rules, entry{long, 2}) },
	} {
		s := *p.state
		add(&s)
		if _, err := Check(p.dir, &s, p.options()); !errors.Is(err, syscall.ENAMETOOLONG) {
			t.Errorf("%s: %v", name, err)
		}
	}
	c := &check{dir: p.dir, opts: p.options()}
	if err := c.addRule(long); err == nil {
		t.Error("addRule: no error")
	}
	if err := c.list(long, status{}, c.addRule); err == nil {
		t.Error("list: no error")
	}
	if err := c.add(long, true, c.addRule); err == nil {
		t.Error("add: no error")
	}
	_, err := os.Stat(p.dir)
	p.must(err)
}

// A link that leads to itself cannot be followed, which is not the same as a
// missing file: the rules it holds are unknown, so nothing is taken for new.
func TestAnIgnoreFileThatCannotBeReadStopsTheCheck(t *testing.T) {
	for _, rel := range []string{".senseignore", ".gitignore", "m/.gitignore"} {
		t.Run(rel, func(t *testing.T) {
			p := newProject(t, "a.rb", "m/b.rb")
			opts := p.options()
			rules, err := opts.Matcher(true)
			p.must(err)
			opts.Matcher = func(bool) (Matcher, error) { return rules, nil } // read before the disk failed
			p.must(os.Symlink(filepath.Base(rel), p.path(rel)))
			if diff, err := Check(p.dir, nil, opts); !errors.Is(err, syscall.ELOOP) {
				t.Errorf("got %+v, %v, want the failure", diff, err)
			}
		})
	}
}

// A folder that changed and cannot be listed again has not lost its files.
func TestAChangedFolderThatCannotBeListedStopsTheCheck(t *testing.T) {
	c := &check{dir: strings.Repeat("x", 2000)}
	p := &partial{check: c, listed: map[string]map[string]bool{}, alive: map[string]bool{}}
	if err := p.keepDir(entry{root, 2}, status{sig: 3, kind: folder}); !errors.Is(err, syscall.ENAMETOOLONG) {
		t.Errorf("error = %v, want the failure", err)
	}
}
