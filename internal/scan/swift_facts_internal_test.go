package scan

import (
	"bytes"
	"strings"
	"testing"
)

// When the Swift files cannot be listed, what is stored of them must stay:
// written back without them, the table would forget every file.
func TestSwiftFactsAreKeptWhenFilesCannotBeListed(t *testing.T) {
	t.Parallel()
	var warn bytes.Buffer
	store := &tsMetaStore{meta: `{"a.swift":[{"t":"Screen","b":"UIViewController"}]}`, failLang: true}
	h := tsHarness(store, &warn)
	h.indexedFiles = []indexedFile{{ID: 1, Path: "b.swift", Language: "swift"}}
	if got := h.syncSwiftFacts(); got.unread != nil || got.signatures != nil {
		t.Errorf("got %+v, want nothing", got)
	}
	if store.written != nil {
		t.Errorf("the stored table was overwritten with %q", *store.written)
	}
	if !strings.Contains(warn.String(), "load swift files") {
		t.Errorf("missing warning in %q", warn.String())
	}
}
