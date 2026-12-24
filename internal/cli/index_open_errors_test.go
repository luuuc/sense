package cli

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/sqlite"
)

type commandResult struct {
	code   int
	stderr string
}

// runEveryQueryCommand runs each command that opens the index and returns its
// exit code and stderr by name.
func runEveryQueryCommand(dir string) map[string]commandResult {
	out := map[string]commandResult{}
	for name, run := range map[string]func(IO) int{
		"graph":       func(cio IO) int { return RunGraph([]string{"Anything"}, cio) },
		"blast":       func(cio IO) int { return RunBlast([]string{"Anything"}, cio) },
		"search":      func(cio IO) int { return RunSearch([]string{"anything"}, cio) },
		"conventions": func(cio IO) int { return RunConventions(nil, cio) },
		"dead":        func(cio IO) int { return RunDead(nil, cio) },
	} {
		var stdout, stderr bytes.Buffer
		code := run(IO{Stdout: &stdout, Stderr: &stderr, Dir: dir})
		out[name] = commandResult{code, stderr.String()}
	}
	return out
}

func TestReadOnlyIndexIsNotCalledCorrupt(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: mode bits don't block writes")
	}
	dir := seedBlastProject(t)
	senseDir := filepath.Join(dir, ".sense")
	if err := os.Chmod(senseDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(senseDir, 0o755) })

	for name, got := range runEveryQueryCommand(dir) {
		if got.code != ExitGeneralError {
			t.Errorf("%s: exit = %d, want %d", name, got.code, ExitGeneralError)
		}
		if !strings.Contains(got.stderr, "cannot be written") || strings.Contains(got.stderr, "corrupt") {
			t.Errorf("%s: stderr = %q, want it to say the index cannot be written", name, got.stderr)
		}
	}
}

func TestDamagedIndexIsCalledCorrupt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		damage func(t *testing.T, path string)
	}{
		{"truncated", func(t *testing.T, path string) {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(path, info.Size()/2); err != nil {
				t.Fatal(err)
			}
		}},
		{"tables the schema cannot be applied to", func(t *testing.T, path string) {
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if _, err := db.Exec("DROP TABLE sense_symbols; CREATE TABLE sense_symbols (x)"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := seedBlastProject(t)
			tc.damage(t, filepath.Join(dir, ".sense", "index.db"))
			for name, got := range runEveryQueryCommand(dir) {
				if got.code != ExitIndexCorrupt || !strings.Contains(got.stderr, "corrupt") {
					t.Errorf("%s: exit = %d, stderr = %q, want the corrupt message and exit %d",
						name, got.code, got.stderr, ExitIndexCorrupt)
				}
			}
		})
	}
}

// TestBusyIndexIsNotCalledCorrupt takes a real lock error from a second
// connection that does not wait. Going through OpenIndex would sit out its
// busy timeout first, for the same error.
func TestBusyIndexIsNotCalledCorrupt(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	holder, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	if _, err := holder.DB().Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	_, busy := other.Exec("BEGIN IMMEDIATE")
	if busy == nil {
		t.Fatal("second writer got the lock, want a busy error")
	}

	var stderr bytes.Buffer
	code := handleIndexOpenError(&stderr, classifyOpenError(path, busy))
	if code != ExitGeneralError {
		t.Errorf("exit = %d, want %d", code, ExitGeneralError)
	}
	if !strings.Contains(stderr.String(), "Try again") || strings.Contains(stderr.String(), "corrupt") {
		t.Errorf("stderr = %q, want it to suggest trying again", stderr.String())
	}
}

func TestUnrecognisedOpenErrorKeepsItsOwnWords(t *testing.T) {
	var stderr bytes.Buffer
	code := handleIndexOpenError(&stderr, classifyOpenError("x/index.db", errors.New("disk on fire")))
	if code != ExitGeneralError || strings.Contains(stderr.String(), "corrupt") ||
		!strings.Contains(stderr.String(), "disk on fire") {
		t.Errorf("exit = %d, stderr = %q, want exit %d and the original message", code, stderr.String(), ExitGeneralError)
	}
}

// A plain file named .sense is a setup mistake, not a damaged or missing index.
func TestSenseDirThatIsAFileIsNotCalledCorrupt(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".sense"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, got := range runEveryQueryCommand(dir) {
		if got.code != ExitGeneralError || strings.Contains(got.stderr, "corrupt") {
			t.Errorf("%s: exit = %d, stderr = %q, want exit %d and no mention of corruption",
				name, got.code, got.stderr, ExitGeneralError)
		}
	}
}
