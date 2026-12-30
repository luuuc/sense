package scan

import (
	"encoding/json"
	"slices"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/resolve"
	"github.com/luuuc/sense/internal/sqlite"
)

// elixir_files.go keeps what every Elixir file says of its modules and of
// config, so that the resolver can read a name the way a file this scan did
// not read does (resolve/elixir.go).

const elixirFilesMetaKey = "elixir_files"

// syncElixirFiles records what the Elixir files of this scan declare and
// returns that of every file.
func (h *harness) syncElixirFiles() map[string][]extract.ElixirFile {
	files := h.filePaths("elixir")
	if len(files) == 0 {
		return nil
	}
	return syncFileTable(h, elixirFilesMetaKey, files, h.elixirFiles)
}

func attachElixir(resolver *resolve.Index, stored map[string][]extract.ElixirFile) {
	files := make(map[string]extract.ElixirFile, len(stored))
	for p, f := range stored {
		files[p] = f[0]
	}
	resolver.WithElixir(files)
}

// addChangedElixir has every Elixir file and template linked again when a
// changed file says something else of its modules than before: an alias, an
// import, a module under a config key, a folder of templates. Any of them can
// change what an untouched file links to, whatever it names. So can a template
// that comes or goes: `render(conn, :show)` names it without its file name.
func (h *harness) addChangedElixir(c *changedSet, changed []*fileResult, gone []string, known map[string]sqlite.CachedFile) {
	before, _ := readFileTable[extract.ElixirFile](h, elixirFilesMetaKey)
	differs := false
	for _, rel := range gone {
		differs = differs || len(before[rel]) > 0 || readBy(rel, "eex")
	}
	for _, fr := range changed {
		_, had := known[fr.Rel]
		differs = differs || fr.Language == "eex" && !had ||
			fr.Language == "elixir" && !sameElixirFile(before[fr.Rel], fr.ElixirFile)
	}
	if !differs {
		return
	}
	for rel, f := range known {
		if readBy(rel, "elixir", "eex") {
			c.relink[f.ID] = true
		}
	}
}

// sameElixirFile compares what a file said with what it says now, as stored:
// an empty list reads back as none.
func sameElixirFile(before []extract.ElixirFile, now *extract.ElixirFile) bool {
	var was, is extract.ElixirFile
	if len(before) > 0 {
		was = before[0]
	}
	if now != nil {
		is = *now
	}
	a, _ := json.Marshal(was)
	b, _ := json.Marshal(is)
	return string(a) == string(b)
}

// readBy reports whether the extractor of one of the languages reads a file.
func readBy(rel string, languages ...string) bool {
	ex := extensionOf(rel)
	return ex != nil && slices.Contains(languages, ex.Language())
}
