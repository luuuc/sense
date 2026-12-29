package scan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/model"
)

// tsMetaStore fakes the five store calls syncTSTables makes, with switchable
// failures, so the degradation paths are pinned without a real index.
type tsMetaStore struct {
	indexStore
	paths      map[int64]string // file id -> path, all TypeScript
	meta       string
	failLang   bool
	failPathsN int // FilePathsByIDs fails on this call number (1-based); 0 never
	failWrite  bool
	pathsCalls int
	written    *string
}

func (s *tsMetaStore) FileIDsByLanguage(_ context.Context, lang string) (map[int64]bool, error) {
	if s.failLang {
		return nil, errors.New("lang boom")
	}
	out := map[int64]bool{}
	if lang == "typescript" {
		for id := range s.paths {
			out[id] = true
		}
	}
	return out, nil
}

func (s *tsMetaStore) FilePathsByIDs(_ context.Context, ids []int64) (map[int64]string, error) {
	s.pathsCalls++
	if s.pathsCalls == s.failPathsN {
		return nil, errors.New("paths boom")
	}
	out := map[int64]string{}
	for _, id := range ids {
		if p, ok := s.paths[id]; ok {
			out[id] = p
		}
	}
	return out, nil
}

func (s *tsMetaStore) ReadMeta(context.Context, string) (string, error) { return s.meta, nil }

func (s *tsMetaStore) WriteMeta(_ context.Context, _, value string) error {
	if s.failWrite {
		return errors.New("write boom")
	}
	s.written = &value
	return nil
}

func (s *tsMetaStore) DeleteMeta(context.Context, string) error {
	if s.failWrite {
		return errors.New("delete boom")
	}
	empty := ""
	s.written = &empty
	return nil
}

func tsHarness(store *tsMetaStore, warn *bytes.Buffer) *harness {
	return &harness{ctx: context.Background(), idx: store, warn: warn}
}

func TestSyncTSTablesDegradesWhenFilesCannotLoad(t *testing.T) {
	t.Parallel()
	for name, store := range map[string]*tsMetaStore{
		"language lookup fails": {paths: map[int64]string{1: "a.ts"}, failLang: true},
		"path lookup fails":     {paths: map[int64]string{1: "a.ts"}, failPathsN: 1},
	} {
		var warn bytes.Buffer
		if got := tsHarness(store, &warn).syncTSTables(); got != nil {
			t.Errorf("%s: got tables %+v, want nil", name, got)
		}
		if !strings.Contains(warn.String(), "boom") {
			t.Errorf("%s: failure not warned: %q", name, warn.String())
		}
	}
}

// Stored forwards survive for unchanged files, are dropped for deleted ones,
// and a corrupt stored value is rebuilt from what this run re-extracted.
func TestSyncTSTablesKeepsAndPrunesStoredForwards(t *testing.T) {
	t.Parallel()
	stored, _ := json.Marshal(map[string][]storedReexport{
		"lib/index.ts":  {{Name: "*", Module: "./lib/a"}},
		"gone/index.ts": {{Name: "*", Module: "./gone/a"}},
	})
	store := &tsMetaStore{paths: map[int64]string{1: "lib/index.ts", 2: "app.ts"}, meta: string(stored)}
	var warn bytes.Buffer
	got := tsHarness(store, &warn).syncTSTables()
	if got == nil || len(got.reexports) != 1 || got.reexports[0].FileID != 1 {
		t.Fatalf("tables = %+v, want only lib/index.ts's forward", got)
	}
	if store.written == nil || strings.Contains(*store.written, "gone") {
		t.Errorf("written = %v, want the deleted file's forward pruned", store.written)
	}

	store = &tsMetaStore{paths: map[int64]string{1: "lib/index.ts"}, meta: "{corrupt"}
	h := tsHarness(store, &warn)
	h.changedFileIDs = []int64{1}
	h.pendingEdges = []pendingEdge{{FileID: 1, Kind: model.EdgeImports, TargetName: "X", TargetImportPath: "./lib/x", TargetInPackage: "X"}}
	got = h.syncTSTables()
	if got == nil || len(got.reexports) != 1 || got.reexports[0].Name != "X" {
		t.Errorf("corrupt meta: tables = %+v, want this run's forward only", got)
	}
}

func TestSyncTSTablesWarnsOnWriteAndChangedLookupFailures(t *testing.T) {
	t.Parallel()
	var warn bytes.Buffer
	store := &tsMetaStore{paths: map[int64]string{1: "a.ts"}, meta: `{"gone.ts":[{"n":"*","m":"./b"}]}`, failWrite: true, failPathsN: 2}
	h := tsHarness(store, &warn)
	h.changedFileIDs = []int64{1}
	if got := h.syncTSTables(); got == nil {
		t.Fatal("tables = nil, want the file table despite the failures")
	}
	for _, want := range []string{"load changed files for ts_reexports", "clear ts_reexports"} {
		if !strings.Contains(warn.String(), want) {
			t.Errorf("missing warning %q in %q", want, warn.String())
		}
	}
	warn.Reset()
	store.meta = ""
	store.failPathsN = 0
	store.pathsCalls = 0
	h.changedFileIDs = []int64{1}
	h.pendingEdges = []pendingEdge{{FileID: 1, Kind: model.EdgeImports, TargetInPackage: "*", TargetImportPath: "./b"}}
	h.syncTSTables()
	if !strings.Contains(warn.String(), "write ts_reexports") {
		t.Errorf("missing write warning in %q", warn.String())
	}
}

// A scan that changes no barrel leaves sense_meta untouched: a watch tick on a
// TS repo must not rewrite the table every time.
func TestSyncTSTablesSkipsTheWriteWhenNothingChanged(t *testing.T) {
	t.Parallel()
	for name, meta := range map[string]string{
		"stored forwards": `{"a.ts":[{"n":"*","m":"./b"}]}`,
		"no forwards":     "",
	} {
		store := &tsMetaStore{paths: map[int64]string{1: "a.ts"}, meta: meta}
		tsHarness(store, &bytes.Buffer{}).syncTSTables()
		if store.written != nil {
			t.Errorf("%s: wrote %q, want no write", name, *store.written)
		}
	}
}
