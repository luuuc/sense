package freshen_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/flock"
	"github.com/luuuc/sense/internal/freshen"
	"github.com/luuuc/sense/internal/index"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/sqlite"
)

// checkedProject is a scanned project under check.
type checkedProject struct {
	t    *testing.T
	root string
	idx  *sqlite.Adapter
	*freshen.Checker
}

func newCheckedProject(t *testing.T, files map[string]string) *checkedProject {
	t.Helper()
	p := &checkedProject{t: t, root: t.TempDir()}
	for rel, text := range files {
		p.write(rel, text)
	}
	if _, err := scan.Run(context.Background(), scan.Options{Root: p.root, Output: io.Discard, Warnings: io.Discard}); err != nil {
		t.Fatal(err)
	}
	p.idx, p.Checker = p.session()
	return p
}

// session is one more process on the project.
func (p *checkedProject) session() (*sqlite.Adapter, *freshen.Checker) {
	p.t.Helper()
	idx, err := sqlite.Open(context.Background(), filepath.Join(p.root, ".sense", "index.db"))
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = idx.Close() })
	return idx, freshen.NewChecker(p.root, idx)
}

func (p *checkedProject) write(rel, text string) {
	p.t.Helper()
	path := filepath.Join(p.root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *checkedProject) names() []string {
	p.t.Helper()
	symbols, err := p.idx.Query(context.Background(), index.Filter{})
	if err != nil {
		p.t.Fatal(err)
	}
	var out []string
	for _, s := range symbols {
		out = append(out, s.Qualified)
	}
	slices.Sort(out)
	return out
}

func (p *checkedProject) wantCheck(c *freshen.Checker, changed bool, names ...string) {
	p.t.Helper()
	got, err := c.Check(context.Background())
	if err != nil {
		p.t.Fatal(err)
	}
	if got != changed || !slices.Equal(p.names(), names) {
		p.t.Errorf("changed %v with %v, want %v with %v", got, p.names(), changed, names)
	}
}

func TestCheckIndexesTheDifference(t *testing.T) {
	p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n", "b.rb": "class B\nend\n"})
	p.wantCheck(p.Checker, false, "A", "B")
	p.write("a.rb", "class A2\nend\n")
	p.write("new/deep/c.rb", "class C\nend\n")
	if err := os.Remove(filepath.Join(p.root, "b.rb")); err != nil {
		t.Fatal(err)
	}
	p.wantCheck(p.Checker, true, "A2", "C")
	p.wantCheck(p.Checker, false, "A2", "C")
	p.write(".sense/config.yml", "ignore: [\"/new/\"]\n")
	p.wantCheck(p.Checker, true, "A2")
}

// What changed between the scan and the first check counts too, deletions
// included, though no state says what the tree looked like.
func TestFirstCheckCatchesUpWithTheTree(t *testing.T) {
	p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n", "b.rb": "class B\nend\n"})
	p.write("a.rb", "class A2\nend\n")
	if err := os.Remove(filepath.Join(p.root, "b.rb")); err != nil {
		t.Fatal(err)
	}
	p.wantCheck(p.Checker, true, "A2")
}

// A second session starts from what the first one saved, and goes on when that
// one is gone.
func TestSessionsShareTheState(t *testing.T) {
	p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n"})
	_, second := p.session()
	p.wantCheck(p.Checker, false, "A")
	p.write("a.rb", "class A2\nend\n")
	p.wantCheck(second, true, "A2")
	p.wantCheck(p.Checker, true, "A2") // changed since its last check, by the other
	p.write("a.rb", "class A3\nend\n")
	p.wantCheck(p.Checker, true, "A3")
	p.wantCheck(second, true, "A3")
	p.wantCheck(second, false, "A3")
}

// Many sessions asked at once over the same edits never leave an older version
// of a file behind.
func TestConcurrentChecksEndWithTheLastVersion(t *testing.T) {
	p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n"})
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		_, c := p.session()
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := c.Check(context.Background()); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	for i := range 40 {
		p.write("a.rb", strings.Repeat("#\n", i)+"class Last"+string(rune('A'+i%26))+"\nend\n")
		time.Sleep(3 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	if _, err := p.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := p.names(); !slices.Equal(got, []string{"LastN"}) {
		t.Errorf("symbols = %v, want LastN", got)
	}
}

// An update that dies leaves blank hashes. A new process finishes it though no
// file changed since. The tree must be old enough for its dates to be trusted.
func TestCheckFinishesAnInterruptedUpdate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n"})
	time.Sleep(2100 * time.Millisecond)
	p.wantCheck(p.Checker, false, "A")
	id, _, err := p.idx.FileMeta(ctx, "a.rb")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.idx.MarkUnlinked(ctx, []int64{id}); err != nil {
		t.Fatal(err)
	}
	_, next := p.session()
	p.wantCheck(next, true, "A")
	if owed, err := p.idx.HasUnfinishedFiles(ctx); owed || err != nil {
		t.Errorf("unfinished files: %v, %v", owed, err)
	}

	// The same with a config that cannot be read: nothing is marked as done.
	if err := p.idx.MarkUnlinked(ctx, []int64{id}); err != nil {
		t.Fatal(err)
	}
	version, err := p.idx.TreeStateVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p.write(".sense/config.yml", "ignore: [")
	_, broken := p.session()
	if _, err := broken.Check(ctx); err == nil {
		t.Error("no error for a broken config")
	}
	if after, err := p.idx.TreeStateVersion(ctx); after != version || err != nil {
		t.Errorf("state saved again: version %d to %d, %v", version, after, err)
	}
}

func TestDamagedStateIsRebuilt(t *testing.T) {
	ctx := context.Background()
	p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n"})
	if _, err := p.idx.SaveTreeState(ctx, []byte("damaged")); err != nil {
		t.Fatal(err)
	}
	p.write("a.rb", "class A2\nend\n")
	p.wantCheck(p.Checker, true, "A2")
	p.wantCheck(p.Checker, false, "A2")
}

// A file that cannot be read keeps its symbols, and is read again at each check
// until it can.
func TestUnreadableFileIsTriedAgain(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every file")
	}
	p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n"})
	p.write("a.rb", "class A2\nend\n")
	path := filepath.Join(p.root, "a.rb")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	p.wantCheck(p.Checker, false, "A")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	p.wantCheck(p.Checker, true, "A2")
}

func TestCheckWaitsForAnotherUpdate(t *testing.T) {
	p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n"})
	p.wantCheck(p.Checker, false, "A")
	lock, err := os.Create(filepath.Join(p.root, ".sense", "update.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	p.write("a.rb", "class A2\nend\n")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := p.Check(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline", err)
	}
	if got := p.names(); !slices.Equal(got, []string{"A"}) {
		t.Errorf("symbols = %v, want the old ones", got)
	}
	// The other process does the same update, and this one finds it done.
	_, other := p.session()
	done := make(chan error)
	go func() {
		_, err := p.Check(context.Background())
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Whichever got the lock second read the fresh file once more. If that was
	// the other one, this check still reports it.
	if _, err := p.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.wantCheck(p.Checker, false, "A2")
}

// The other process has the last word here, whatever the timing.
func TestCheckReportsWhatAnotherProcessDidLast(t *testing.T) {
	p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n"})
	p.wantCheck(p.Checker, false, "A")
	_, other := p.session()
	p.write("a.rb", "class A2\nend\n")
	p.wantCheck(p.Checker, true, "A2")
	if _, err := other.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.wantCheck(p.Checker, true, "A2")
	p.wantCheck(p.Checker, false, "A2")
}

func TestCheckReportsWhatStopsIt(t *testing.T) {
	ctx := context.Background()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n"})
	if _, err := p.Check(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the cancellation", err)
	}
	for name, tc := range map[string]struct {
		damage func(p *checkedProject) error
		want   string
	}{
		"no scan finished": {func(p *checkedProject) error {
			return p.idx.Rebuild(ctx)
		}, "not complete"},
		"closed index": {func(p *checkedProject) error { return p.idx.Close() }, "not complete"},
		"no state table": {func(p *checkedProject) error {
			_, err := p.idx.DB().Exec(`DROP TABLE sense_tree_state`)
			return err
		}, "TreeStateVersion"},
		"no saved state column": {func(p *checkedProject) error {
			_, err := p.idx.DB().Exec(`ALTER TABLE sense_tree_state DROP COLUMN state`)
			return err
		}, "sqlite TreeState:"},
		"no path column": {func(p *checkedProject) error {
			_, err := p.idx.DB().Exec(`ALTER TABLE sense_files RENAME COLUMN path TO other`)
			return err
		}, "FilePaths"},
		"broken ignore file": {func(p *checkedProject) error {
			return os.Mkdir(filepath.Join(p.root, ".senseignore"), 0o755)
		}, "ignore matcher"},
		"no file table": {func(p *checkedProject) error {
			_, err := p.idx.DB().Exec(`DROP TABLE sense_files`)
			return err
		}, "HasUnfinishedFiles"},
		"broken config": {func(p *checkedProject) error {
			return os.WriteFile(filepath.Join(p.root, ".sense/config.yml"), []byte("ignore: ["), 0o644)
		}, "load config"},
		"no lock file": {func(p *checkedProject) error {
			lock := filepath.Join(p.root, ".sense/update.lock")
			return errors.Join(os.Remove(lock), os.Mkdir(lock, 0o755))
		}, "open lock"},
		"no name table": {func(p *checkedProject) error {
			_, err := p.idx.DB().Exec(`DROP TABLE sense_symbols`)
			return err
		}, "update the index"},
		"state cannot be saved": {func(p *checkedProject) error {
			_, err := p.idx.DB().Exec(`CREATE TRIGGER refuse BEFORE INSERT ON sense_tree_state BEGIN SELECT RAISE(ABORT, 'refused'); END`)
			return err
		}, "SaveTreeState"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n"})
			p.write("a.rb", "class A2\nend\n")
			if err := tc.damage(p); err != nil {
				t.Fatal(err)
			}
			if _, err := p.Check(ctx); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// The other session handled the new rule, so this one sees no change in the
// ignore file, only a state that is not its own.
func TestASessionFollowsRulesAnotherOneRead(t *testing.T) {
	t.Parallel()
	p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n", "m/b.rb": "class B\nend\n"})
	_, second := p.session()
	p.wantCheck(second, false, "A", "B")
	p.write("c.rb", "class C\nend\n") // has the second session read the rules
	p.wantCheck(second, true, "A", "B", "C")
	p.write(".gitignore", "/m/\n")
	time.Sleep(2100 * time.Millisecond) // a fresh ignore file is read again anyway
	p.wantCheck(p.Checker, true, "A", "C")
	p.write("m/d.rb", "class D\nend\n")
	p.write("e.rb", "class E\nend\n")
	p.write("m2/f.rb", "class F\nend\n")
	p.wantCheck(second, true, "A", "C", "E", "F")
}

func TestARaisedSizeLimitBringsInLargerFiles(t *testing.T) {
	t.Parallel()
	large := "class Large\nend\n" + strings.Repeat("# filler\n", 300)
	p := newCheckedProject(t, map[string]string{
		".sense/config.yml": "scan: {max_file_size_kb: 1}\n",
		"a.rb":              "class A\nend\n",
		"large.rb":          large,
	})
	time.Sleep(2100 * time.Millisecond) // until the dates are trusted
	p.wantCheck(p.Checker, false, "A")
	p.write(".sense/config.yml", "scan: {max_file_size_kb: 100}\n")
	p.wantCheck(p.Checker, true, "A", "Large")
}

func TestCheckLeavesALargeChangeToALaterOne(t *testing.T) {
	p := newCheckedProject(t, map[string]string{"a.go": "package a\n", "b.go": "package a\n", "c.go": "package a\n"})
	p.MaxFiles = 1
	if _, err := p.Check(t.Context()); err != nil {
		t.Fatalf("files that did not change should not count: %v", err)
	}
	for _, name := range []string{"d.go", "e.go"} {
		if err := os.WriteFile(filepath.Join(p.root, name), []byte("package a\n\nfunc F() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var many *scan.TooManyFilesError
	if _, err := p.Check(t.Context()); !errors.As(err, &many) || many.Files != 2 || p.Behind() != 2 || !strings.Contains(err.Error(), "2 files changed") {
		t.Errorf("err = %v, behind = %d, want 2 files too many", err, p.Behind())
	}
	if unfinished, err := p.idx.HasUnfinishedFiles(t.Context()); unfinished || err != nil {
		t.Errorf("unfinished = %v, err = %v, want nothing written", unfinished, err)
	}
	p.MaxFiles = 0
	if changed, err := p.Check(t.Context()); !changed || err != nil || p.Behind() != 0 {
		t.Errorf("changed = %v, err = %v, behind = %d, want the update", changed, err, p.Behind())
	}
}

// A file that the index refused is tried again though nothing on disk changed
// since. It must be old enough for its dates to be trusted, or it would be read
// again anyway.
func TestAFileTheIndexRefusedIsTriedAgain(t *testing.T) {
	t.Parallel()
	p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n", "b.rb": "class B\nend\n"})
	p.wantCheck(p.Checker, false, "A", "B")
	p.write("a.rb", "class A2\nend\n")
	time.Sleep(2100 * time.Millisecond)
	for _, sql := range []string{
		`CREATE TRIGGER refuse BEFORE INSERT ON sense_file_refs BEGIN SELECT RAISE(ABORT, 'refused'); END`,
		`DROP TRIGGER refuse`,
	} {
		if _, err := p.idx.DB().Exec(sql); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Check(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	p.wantCheck(p.Checker, false, "A2", "B")
}

// Every file looks new to the first check, which says nothing of how many the
// index is behind.
func TestAFirstCheckCutShortDoesNotKnowHowFarBehindItIs(t *testing.T) {
	p := newCheckedProject(t, map[string]string{"a.rb": "class A\nend\n", "b.rb": "class B\nend\n"})
	release, err := flock.Exclusive(context.Background(), scan.UpdateLock(filepath.Join(p.root, ".sense")))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := p.Check(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
	if got := p.Behind(); got != -1 {
		t.Errorf("behind = %d, want unknown", got)
	}
}
