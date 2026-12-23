package dead_test

import (
	"context"
	"io"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/dead"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/sqlite"
)

const invoiceSource = `class Invoice
  def total
    1
  end

  private

  def rounding_rule
    2
  end
end

class Billing
  def go
    Invoice.new.total
  end
end
Billing.new.go
`

// A live update that starts using a name has to say so: the symbol was proven
// dead because no file wrote its name.
func TestNameUsedInALiveUpdateIsNoLongerDead(t *testing.T) {
	root := liveRepo(t)
	liveUpdate(t, root)
	if got := isDead(t, root); got {
		t.Error("rounding_rule is dead after a live update that uses it")
	}
}

// An index whose live updates kept the hash and lost the names heals on the
// next plain scan, though no file changed. It is read again once, not on
// every scan.
func TestPlainScanRecoversNamesALiveUpdateLost(t *testing.T) {
	root := liveRepo(t)
	liveUpdate(t, root)
	setMeta(t, root, `UPDATE sense_meta SET value = '["Billing","Invoice","go","new","total"]' WHERE key = 'mentioned_names:ruby'`)
	setMeta(t, root, `DELETE FROM sense_meta WHERE key = 'names_recorded'`)
	if !isDead(t, root) {
		t.Fatal("the fixture does not reproduce the lost name")
	}

	res := scanRepo(t, root)
	if isDead(t, root) {
		t.Error("a plain scan did not recover the lost name")
	}
	if res.Changed != 0 || res.Skipped != 2 {
		t.Errorf("changed %d, skipped %d: reading names must rewrite no file", res.Changed, res.Skipped)
	}

	setMeta(t, root, `UPDATE sense_meta SET value = '["Billing","Invoice","go","new"]' WHERE key = 'mentioned_names:ruby'`)
	scanRepo(t, root)
	if !isDead(t, root) {
		t.Error("a marked index had its unchanged files read again")
	}
}

func liveRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "invoice.rb"), invoiceSource)
	writeFile(t, filepath.Join(root, "report.rb"), "class Report\nend\n")
	scanRepo(t, root)
	if !isDead(t, root) {
		t.Fatal("rounding_rule is not dead to begin with")
	}
	return root
}

func liveUpdate(t *testing.T, root string) {
	t.Helper()
	writeFile(t, filepath.Join(root, "report.rb"), "class Report\n  def run(x)\n    x.fetch(:rounding_rule)\n  end\nend\n")
	withIndex(t, root, func(idx *sqlite.Adapter) {
		_, err := scan.RunIncremental(context.Background(), scan.IncrementalOptions{
			Root: root, Idx: idx, Changed: []string{"report.rb"}, Output: io.Discard, Warnings: io.Discard,
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func scanRepo(t *testing.T, root string) *scan.Result {
	t.Helper()
	res, err := scan.Run(context.Background(), scan.Options{Root: root, Quiet: true, Output: io.Discard, Warnings: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func withIndex(t *testing.T, root string, use func(*sqlite.Adapter)) {
	t.Helper()
	idx, err := sqlite.Open(context.Background(), filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()
	use(idx)
}

func setMeta(t *testing.T, root, query string) {
	t.Helper()
	withIndex(t, root, func(idx *sqlite.Adapter) {
		if _, err := idx.DB().Exec(query); err != nil {
			t.Fatal(err)
		}
	})
}

func isDead(t *testing.T, root string) bool {
	t.Helper()
	found := false
	withIndex(t, root, func(idx *sqlite.Adapter) {
		res, err := dead.FindDead(context.Background(), idx.DB(), dead.Options{})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range res.Findings {
			if f.Symbol.Name == "rounding_rule" && f.Verdict == dead.VerdictDead {
				found = true
			}
		}
	})
	return found
}
