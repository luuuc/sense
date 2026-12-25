package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/flock"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/sqlite"
)

// currentProject is a scanned project whose files the test then changes.
type currentProject struct {
	*testing.T
	dir string
}

func newCurrentProject(t *testing.T) currentProject {
	t.Helper()
	p := currentProject{t, t.TempDir()}
	p.write(".sense/config.yml", "embeddings:\n  enabled: false\n")
	p.write("shop.rb", "class Shop\n  def open\n    Till.new.count\n  end\nend\n")
	p.write("till.rb", "class Till\n  def count\n  end\nend\n")
	if _, err := scan.Run(context.Background(), scan.Options{Root: p.dir, Output: io.Discard, Warnings: io.Discard}); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p currentProject) write(rel, text string) {
	p.Helper()
	path := filepath.Join(p.dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		p.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		p.Fatal(err)
	}
}

func (p currentProject) git(args ...string) {
	p.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = p.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		p.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (p currentProject) run(command func([]string, IO) int, args ...string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	code = command(args, IO{Stdout: &out, Stderr: &errs, Dir: p.dir})
	return code, out.String(), errs.String()
}

// wantKnown checks that graph knows exactly those of the names that it should.
func (p currentProject) wantKnown(known bool, names ...string) {
	p.Helper()
	want := map[bool]int{true: ExitSuccess, false: ExitSymbolIssue}[known]
	for _, name := range names {
		if code, _, stderr := p.run(RunGraph, name); code != want || strings.Contains(stderr, "Note:") {
			p.Errorf("graph %s: exit %d, want %d: %s", name, code, want, stderr)
		}
	}
}

func TestCommandsAnswerFromTheFilesAsTheyAre(t *testing.T) {
	p := newCurrentProject(t)
	p.git("init", "--quiet", "-b", "main")
	p.write(".gitignore", ".sense\n")
	p.git("add", ".")
	p.git("commit", "--quiet", "-m", "one")

	p.write("till.rb", "class Till\n  def tally\n  end\nend\n")
	p.wantKnown(true, "Till#tally")
	p.wantKnown(false, "Till#count")

	p.write("bank.rb", "class Bank\n  def pay\n    Till.new.tally\n  end\nend\n")
	p.wantKnown(true, "Bank#pay")

	if err := os.Remove(filepath.Join(p.dir, "shop.rb")); err != nil {
		t.Fatal(err)
	}
	p.wantKnown(false, "Shop")

	p.git("checkout", "--quiet", "-b", "other")
	p.git("add", "-A")
	p.git("commit", "--quiet", "-m", "two")
	p.git("checkout", "--quiet", "main")
	p.wantKnown(true, "Shop#open", "Till#count")
	p.wantKnown(false, "Bank", "Till#tally")
}

// Each command is the first to run after an edit.
func TestEveryQueryCommandChecksTheFiles(t *testing.T) {
	const written = "class Fresh\n  def brand_new\n    Till.new.count\n  end\nend\n"
	for name, tc := range map[string]struct {
		command func([]string, IO) int
		args    []string
		want    string
	}{
		"graph":  {RunGraph, []string{"Fresh#brand_new"}, "brand_new"},
		"blast":  {RunBlast, []string{"Till#count"}, "brand_new"},
		"search": {RunSearch, []string{"brand_new", "--json"}, `"symbol": "Fresh#brand_new"`},
		"dead":   {RunDead, nil, "Fresh (class)"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newCurrentProject(t)
			p.write("fresh.rb", written)
			code, stdout, stderr := p.run(tc.command, tc.args...)
			if code != ExitSuccess || !strings.Contains(stdout, tc.want) {
				t.Errorf("exit %d, no %s in: %s%s", code, tc.want, stdout, stderr)
			}
		})
	}
	t.Run("blast --diff", func(t *testing.T) {
		p := newCurrentProject(t)
		p.git("init", "--quiet", "-b", "main")
		p.write(".gitignore", ".sense\n")
		p.git("add", ".")
		p.git("commit", "--quiet", "-m", "one")
		p.write("till.rb", "class Till\n  def count\n  end\n\n  def tally\n  end\nend\n")
		if code, stdout, stderr := p.run(RunBlast, "--diff", "HEAD"); code != ExitSuccess || !strings.Contains(stdout, "2 modified symbols") {
			t.Errorf("exit %d, not 2 symbols in: %s%s", code, stdout, stderr)
		}
	})
	t.Run("conventions", func(t *testing.T) {
		p := newCurrentProject(t)
		_, before, _ := p.run(RunConventions, "--json")
		p.write("fresh.rb", written)
		if _, after, _ := p.run(RunConventions, "--json"); after == before {
			t.Errorf("the new file changed nothing: %s", after)
		}
	})
}

func TestACommandAnswersAndSaysSoWhenItCannotCatchUp(t *testing.T) {
	limit := answerLimit
	answerLimit = 200 * time.Millisecond
	t.Cleanup(func() { answerLimit = limit })

	t.Run("another update is running", func(t *testing.T) {
		p := newCurrentProject(t)
		p.wantKnown(true, "Shop")
		release, err := flock.Exclusive(context.Background(), scan.UpdateLock(filepath.Join(p.dir, ".sense")))
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		p.write("bank.rb", "class Bank\nend\n")
		start := time.Now()
		code, stdout, stderr := p.run(RunSearch, "Shop")
		if code != ExitSuccess || !strings.Contains(stdout, "Shop") {
			t.Errorf("exit %d: %s", code, stdout)
		}
		if !strings.Contains(stderr, "file(s) behind") || !strings.Contains(stderr, "sense scan") {
			t.Errorf("stderr = %q", stderr)
		}
		if waited := time.Since(start); waited > 2*time.Second {
			t.Errorf("waited %v", waited)
		}
	})

	t.Run("no scan has finished", func(t *testing.T) {
		dir := seedGraphProject(t)
		var stdout, stderr bytes.Buffer
		if code := RunGraph([]string{"Order#finalize"}, IO{Stdout: &stdout, Stderr: &stderr, Dir: dir}); code != ExitSuccess {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "may be incomplete") {
			t.Errorf("stderr = %q", stderr.String())
		}
	})
}

func TestSearchEmbedsWhatWasJustWritten(t *testing.T) {
	p := newCurrentProject(t)
	p.write(".sense/config.yml", "embeddings:\n  enabled: true\n")
	p.write("bank.rb", "class Bank\nend\n")
	if code, _, stderr := p.run(RunSearch, "money"); code != ExitSuccess || stderr != "" {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	idx, err := OpenIndex(context.Background(), p.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()
	if left, err := idx.EmbeddingDebtCount(context.Background()); err != nil || left != 0 {
		t.Errorf("%d symbols not embedded, %v", left, err)
	}
}

func TestASearchThatRanOutOfTimeSaysSoOnce(t *testing.T) {
	limit := answerLimit
	answerLimit = 200 * time.Millisecond
	t.Cleanup(func() { answerLimit = limit })
	p := newCurrentProject(t)
	p.write(".sense/config.yml", "embeddings:\n  enabled: true\n")
	release, err := flock.Exclusive(context.Background(), scan.UpdateLock(filepath.Join(p.dir, ".sense")))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	p.write("bank.rb", "class Bank\nend\n")
	if _, _, stderr := p.run(RunSearch, "Shop"); strings.Count(stderr, "\n") != 1 {
		t.Errorf("stderr = %q, want one line", stderr)
	}
}

// With nothing to update, a writer in the way is no reason to wait. With an
// update to do, SQLite gives up after 5 s, and the command does not ask twice.
func TestACommandWaitsOnlyOnceForABusyDatabase(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for SQLite's 5 s busy timeout")
	}
	t.Parallel()
	p := newCurrentProject(t)
	time.Sleep(2100 * time.Millisecond) // files changed just now are read again
	p.wantKnown(true, "Shop")
	writer, err := sqlite.Open(context.Background(), filepath.Join(p.dir, ".sense", "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	if _, err := writer.DB().Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		edit string
		most time.Duration
		note bool
	}{{"", 2 * time.Second, false}, {"class Bank\nend\n", 8 * time.Second, true}} {
		if tc.edit != "" {
			p.write("bank.rb", tc.edit)
		}
		start := time.Now()
		code, stdout, stderr := p.run(RunSearch, "Shop")
		if waited := time.Since(start); waited > tc.most {
			t.Errorf("waited %v, want at most %v", waited, tc.most)
		}
		if code != ExitSuccess || !strings.Contains(stdout, "Shop") || strings.Contains(stderr, "Note:") != tc.note {
			t.Errorf("exit %d, stdout %q, stderr %q, want a note: %v", code, stdout, stderr, tc.note)
		}
	}
}

// slowReader is a pager that is left open.
type slowReader struct{ onWrite func() }

func (r slowReader) Write(b []byte) (int, error) { r.onWrite(); return len(b), nil }

func TestAnOpenPagerDoesNotHoldUpUpdates(t *testing.T) {
	p := newCurrentProject(t)
	printed := false
	RunGraph([]string{"Shop"}, IO{Stderr: io.Discard, Dir: p.dir, Stdout: slowReader{func() {
		printed = true
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		release, err := flock.Exclusive(ctx, scan.UpdateLock(filepath.Join(p.dir, ".sense")))
		if err != nil {
			t.Errorf("the index is locked while the answer is printed: %v", err)
			return
		}
		release()
	}}})
	if !printed {
		t.Error("nothing printed")
	}
}

func TestSearchGoesOnWithoutAModelToEmbedWith(t *testing.T) {
	p := newCurrentProject(t)
	p.write(".sense/config.yml", "embeddings:\n  enabled: true\n")
	p.write("bank.rb", "class Bank\nend\n")
	cache := filepath.Join(t.TempDir(), "a file, not a folder")
	if err := os.WriteFile(cache, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SENSE_CACHE_DIR", cache)
	code, stdout, stderr := p.run(RunSearch, "Bank")
	if code != ExitSuccess || !strings.Contains(stdout, "bank.rb") {
		t.Errorf("exit %d: %s, want Bank found by keyword", code, stdout)
	}
	if !strings.Contains(stderr, "embed new symbols") {
		t.Errorf("stderr = %q, want why the search went without meaning", stderr)
	}
}

// No update may start under a command, or it reads half of it and says nothing.
func TestNoUpdateStartsWhileACommandReads(t *testing.T) {
	p := newCurrentProject(t)
	once, cancel := context.WithCancel(context.Background())
	cancel()
	locked := func() bool {
		release, err := flock.Exclusive(once, scan.UpdateLock(filepath.Join(p.dir, ".sense")))
		if err != nil {
			return true
		}
		release()
		return false
	}
	_, done, err := openCurrentIndex(context.Background(), &IO{Stdout: io.Discard, Stderr: io.Discard, Dir: p.dir})
	if err != nil {
		t.Fatal(err)
	}
	if !locked() {
		t.Error("an update could start while the command reads")
	}
	done()
	if locked() {
		t.Error("the command still keeps updates away")
	}
}
