package watch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/luuuc/sense/internal/embed"
	"github.com/luuuc/sense/internal/freshen"
	"github.com/luuuc/sense/internal/scan/scantest"
	"github.com/luuuc/sense/internal/sqlite"
)

// lines keeps what is written, for a test that reads it meanwhile.
type lines struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *lines) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Contains(l.text.String(), s)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for: %s", what)
		}
	}
}

func TestRunFollowsEditsUntilStopped(t *testing.T) {
	repo := scantest.NewRepo(t, map[string]string{"main.go": "package main\n\nfunc Hello() {}\n"})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	out, done := &lines{}, make(chan error, 1)
	go func() { done <- Run(ctx, repo.Root, false, out) }()

	eventually(t, "the first scan", func() bool { return out.has("watching for changes") })
	if !freshen.InSession(repo.Root) {
		t.Error("the index should be in session")
	}
	repo.Write("added/new.go", "package added\n\nfunc Added() {}\n")
	eventually(t, "the update", func() bool { return out.has("index updated") })
	if n := count(t, repo.Root, "SELECT COUNT(*) FROM sense_symbols WHERE name = 'Added'"); n != 1 {
		t.Errorf("Added is in the index %d times, want 1", n)
	}

	stop()
	if err := <-done; err != nil {
		t.Errorf("Run = %v, want nil once stopped", err)
	}
	if freshen.InSession(repo.Root) {
		t.Error("the index should be out of session once stopped")
	}
}

func count(t *testing.T, root, query string) (n int) {
	t.Helper()
	idx, err := sqlite.Open(context.Background(), filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()
	if err := idx.DB().QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRunFailsWithoutAnIndex(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), file, false, io.Discard); err == nil || !strings.Contains(err.Error(), "initial scan") {
		t.Errorf("Run = %v, want that the scan failed", err)
	}
}

func TestBeginLeavesNothingOpenWhenItFails(t *testing.T) {
	root := t.TempDir()
	if _, _, _, err := begin(context.Background(), root); err == nil {
		t.Error("without a .sense folder it should fail")
	}
	if err := os.MkdirAll(filepath.Join(root, ".sense", "index.db"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := begin(context.Background(), root); err == nil || !strings.Contains(err.Error(), "open the index") {
		t.Errorf("err = %v, want that the index does not open", err)
	}
	if freshen.InSession(root) {
		t.Error("the session should have ended")
	}
}

func TestRunEmbedsWhatChanges(t *testing.T) {
	probe, err := embed.NewBundledEmbedder(0)
	if err != nil {
		t.Skipf("no embedding model: %v", err)
	}
	_ = probe.Close()
	repo := scantest.NewRepo(t, map[string]string{"main.go": "package main\n\nfunc Hello() {}\n"})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	out, done := &lines{}, make(chan error, 1)
	go func() { done <- Run(ctx, repo.Root, true, out) }()

	eventually(t, "the embedding of the scan", func() bool { return out.has("1 symbols embedded") })
	repo.Write("new.go", "package main\n\nfunc Added() {}\n\nfunc AddedToo() {}\n")
	eventually(t, "the embedding of the change", func() bool { return out.has("2 symbols embedded") })
	stop()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// After a failure or an update it checks again soon. When nothing changes, the
// pause grows with the time a check takes.
func TestChecksPauseLongerOnLargeRepos(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(context.Background())
		begin, out := time.Now(), &lines{}
		var at []time.Duration
		check := func(context.Context) (bool, error) {
			at = append(at, time.Since(begin))
			switch len(at) {
			case 1:
				return false, errors.New("disk on fire")
			case 2, 3:
				return true, nil
			case 4:
				return false, nil
			case 5:
				time.Sleep(200 * time.Millisecond)
				return false, nil
			case 6:
				time.Sleep(5 * time.Second)
				return false, nil
			}
			stop()
			return false, ctx.Err()
		}
		changes := make(chan struct{}, 1)
		checkRepeatedly(ctx, check, changes, func(f string, a ...any) { _, _ = fmt.Fprintf(out, f, a...) })

		want := []time.Duration{0, 2 * time.Second, 4 * time.Second, 6 * time.Second, 8 * time.Second, 12200 * time.Millisecond, 27200 * time.Millisecond}
		if fmt.Sprint(at) != fmt.Sprint(want) {
			t.Errorf("checks at %v, want %v", at, want)
		}
		if len(changes) != 1 {
			t.Error("the changes should have been told")
		}
		if !out.has("disk on fire") {
			t.Error("the failure should have been logged")
		}
	})
}

func TestEmbedsAfterTheScanAndAfterEachChange(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	changes, out, runs := make(chan struct{}, 1), &lines{}, 0
	embedAfter(ctx, changes, func() (int, error) {
		runs++
		switch runs {
		case 1:
			changes <- struct{}{}
			return 7, nil
		case 2:
			changes <- struct{}{}
			return 0, errors.New("no model")
		}
		stop()
		return 0, ctx.Err()
	}, func(f string, a ...any) { _, _ = fmt.Fprintf(out, f+"\n", a...) })
	if runs != 3 || !out.has("7 symbols embedded") || !out.has("embedding failed: no model") || out.has("canceled") {
		t.Errorf("%d runs, log:\n%s", runs, out.text.String())
	}
}
