package scan

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/sqlite"
)

var errInjectedMeta = errors.New("injected meta failure")

// faultMetaStore fails the write of one sense_meta key.
type faultMetaStore struct {
	*sqlite.Adapter
	failKey string
}

func (f *faultMetaStore) WriteMeta(ctx context.Context, key, value string) error {
	if key == f.failKey {
		return errInjectedMeta
	}
	return f.Adapter.WriteMeta(ctx, key, value)
}

// A name that could not be recorded must not lose its file's place in the
// queue: with the hash stored, no scan would read the file again and what it
// uses would read as dead for good.
func TestNoFileIsWrittenWhenItsNamesAreNot(t *testing.T) {
	const python = "import x\n\n@x.route('/')\ndef page():\n    return other_page()\n"
	for _, key := range []string{mentionedNamesKey("python"), pythonDecoratedMetaKey, namesRecordedMetaKey} {
		t.Run(key, func(t *testing.T) {
			dir := t.TempDir()
			writeSource(t, dir, "a.py", python)
			adapter := openIndex(t, dir)
			t.Cleanup(func() { _ = adapter.Close() })

			full := newWalkHarness(&faultMetaStore{adapter, key})
			t.Cleanup(full.closeParsers)
			entries := []walkEntry{{filepath.Join(dir, "a.py"), "a.py"}}
			results, err := full.parseAllFiles(entries, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := full.accountAndWrite(entries, results, nil); !errors.Is(err, errInjectedMeta) {
				t.Errorf("full scan: err = %v, want the injected one", err)
			}
			if key != namesRecordedMetaKey { // a live update does not write the mark
				live := newWalkHarness(&faultMetaStore{adapter, key})
				t.Cleanup(live.closeParsers)
				if err := live.processFiles(dir, []string{"a.py"}, nil); !errors.Is(err, errInjectedMeta) {
					t.Errorf("live update: err = %v, want the injected one", err)
				}
			}
			if files, err := adapter.FileHashMap(context.Background()); err != nil || len(files) != 0 {
				t.Errorf("files = %v, err = %v, want none written", files, err)
			}
		})
	}
	t.Run("dispatch names", func(t *testing.T) {
		dir := t.TempDir()
		writeSource(t, dir, "a.rb", "class A\n  def go\n    send(:run)\n  end\nend\n")
		adapter := openIndex(t, dir)
		t.Cleanup(func() { _ = adapter.Close() })
		_, err := RunIncremental(context.Background(), IncrementalOptions{
			Root: dir, Idx: adapter, Changed: []string{"a.rb"}, Output: io.Discard, Warnings: io.Discard,
		})
		if err != nil {
			t.Fatal(err)
		}
		if names, err := readDispatchNames(context.Background(), adapter, "ruby"); err != nil || len(names) == 0 {
			t.Errorf("a live update recorded %v, err = %v", names, err)
		}
		live := newWalkHarness(&faultMetaStore{adapter, dispatchNamesKey("ruby")})
		t.Cleanup(live.closeParsers)
		writeSource(t, dir, "a.rb", "class A\n  def go\n    send(:walk)\n  end\nend\n")
		if err := live.processFiles(dir, []string{"a.rb"}, nil); !errors.Is(err, errInjectedMeta) {
			t.Errorf("err = %v, want the injected one", err)
		}
	})
}
