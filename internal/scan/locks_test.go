package scan_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/embed"
	"github.com/luuuc/sense/internal/embed/embedtest"
	"github.com/luuuc/sense/internal/flock"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/scan/scantest"
	"github.com/luuuc/sense/internal/sqlite"
)

func TestAScanWaitsForTheUpdateInProgress(t *testing.T) {
	repo := scantest.NewRepo(t, map[string]string{"a.rb": "class A\nend\n"})
	_, a := repo.Scan(scan.Options{})
	_ = a.Close()
	release, err := flock.Exclusive(context.Background(), scan.UpdateLock(filepath.Join(repo.Root, ".sense")))
	if err != nil {
		t.Fatal(err)
	}
	opts := quietOpts(repo.Root)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := scan.Run(cancelled, opts); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want that the scan waited until it was cancelled", err)
	}
	release()
	if _, err := scan.Run(context.Background(), opts); err != nil {
		t.Errorf("after the update: %v", err)
	}
}

func TestAFailedScanLeavesNoLock(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".sense", "index.db"), 0o755); err != nil { // a folder, not a file
		t.Fatal(err)
	}
	if _, err := scan.Run(context.Background(), quietOpts(root)); err == nil {
		t.Fatal("expected an error")
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel() // try once
	release, err := flock.Exclusive(cancelled, scan.UpdateLock(filepath.Join(root, ".sense")))
	if err != nil {
		t.Fatalf("the lock is still held: %v", err)
	}
	release()
}

// editsWhileEmbedding changes the index between the moment a symbol's text is
// read and the moment its vector is written.
type editsWhileEmbedding struct {
	*embedtest.FakeEmbedder
	edit func()
}

func (e *editsWhileEmbedding) Embed(ctx context.Context, in []embed.EmbedInput) ([][]float32, error) {
	if e.edit != nil {
		e.edit()
		e.edit = nil
	}
	return e.FakeEmbedder.Embed(ctx, in)
}

// The vector of a text that an update replaced meanwhile must not be kept: it
// would stay until the next edit of the file.
func TestNoVectorForATextThatChangedMeanwhile(t *testing.T) {
	ctx := context.Background()
	repo := scantest.NewRepo(t, map[string]string{
		"a.rb": "class A\n  def go\n    1\n  end\nend\n",
		"b.rb": "class B\nend\n",
	})
	_, idx := repo.Scan(scan.Options{})
	model := &editsWhileEmbedding{embedtest.NewFakeEmbedder(embed.Dimensions), func() {
		repo.Write("a.rb", "class A\n  def go\n    2\n  end\nend\n")
		_, other := repo.Scan(scan.Options{})
		_ = other.Close()
	}}
	n, err := scan.EmbedPendingWith(ctx, idx, repo.Root, model)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := idx.SymbolsWithoutEmbeddings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range pending {
		names = append(names, s.Qualified)
	}
	if n != 2 || len(names) != 1 || names[0] != "A#go" {
		t.Errorf("%d embedded, %v pending, want 2 and only A#go", n, names)
	}
	if _, err := scan.EmbedPendingWith(ctx, idx, repo.Root, model); err != nil {
		t.Fatal(err)
	}
	if debt, err := idx.EmbeddingDebtCount(ctx); debt != 0 || err != nil {
		t.Errorf("%d pending after the next run, %v", debt, err)
	}
}

func TestTwoSessionsNeverEmbedTheSameSymbol(t *testing.T) {
	repo := scantest.NewRepo(t, map[string]string{"a.rb": "class A\n  def go\n  end\nend\n", "b.rb": "class B\nend\n"})
	_, one := repo.Scan(scan.Options{})
	_, two := repo.Scan(scan.Options{})
	debt, err := one.EmbeddingDebtCount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var embedded atomic.Int64
	for _, idx := range []*sqlite.Adapter{one, two} {
		wg.Go(func() {
			model := &editsWhileEmbedding{embedtest.NewFakeEmbedder(embed.Dimensions), func() { time.Sleep(100 * time.Millisecond) }}
			n, err := scan.EmbedPendingWith(context.Background(), idx, repo.Root, model)
			if err != nil {
				t.Error(err)
			}
			embedded.Add(int64(n))
		})
	}
	wg.Wait()
	if int(embedded.Load()) != debt {
		t.Errorf("%d symbols embedded, want each of the %d once", embedded.Load(), debt)
	}
}

// Another process can write without the update lock, as when it embeds. A
// rebuild that it turns away must leave the index as it was, and no lock.
func TestARebuildThatIsTurnedAwayKeepsTheIndex(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for SQLite's 5 s busy timeout")
	}
	// Not parallel: it tries the lock once at the end, and a process started
	// by a test running beside it holds a copy of the lock's file for a moment.
	repo := scantest.NewRepo(t, map[string]string{"a.rb": "class A\nend\n"})
	_, other := repo.Scan(scan.Options{})
	defer func() { _ = other.Close() }()
	if _, err := other.DB().Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	opts := quietOpts(repo.Root)
	opts.Rebuild = true
	if _, err := scan.Run(context.Background(), opts); !sqlite.IsBusy(err) || !strings.Contains(err.Error(), "rebuild index") {
		t.Errorf("err = %v, want that the index is busy", err)
	}
	if _, err := other.DB().Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if got := symbolCount(t, repo.Root); got != 1 {
		t.Errorf("%d symbols left, want 1", got)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel() // try once
	release, err := flock.Exclusive(cancelled, scan.UpdateLock(filepath.Join(repo.Root, ".sense")))
	if err != nil {
		t.Fatalf("the lock is still held: %v", err)
	}
	release()
}
