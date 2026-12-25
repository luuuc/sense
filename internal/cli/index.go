package cli

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/luuuc/sense/internal/flock"
	"github.com/luuuc/sense/internal/freshen"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/sqlite"
)

// Sentinel errors the command runners map to exit codes 3 and 4 per
// .doc/definition/06-mcp-and-cli.md. ErrIndexMissing fires before
// any SQL — we check the file exists and bail with a helpful hint.
// ErrIndexCorrupt fires when SQLite cannot use the file's content.
// ErrIndexBusy and ErrIndexReadOnly leave the index intact, so they exit 1
// and never suggest a rebuild.
var (
	ErrIndexMissing  = errors.New("index not found")
	ErrIndexCorrupt  = errors.New("index corrupt")
	ErrIndexBusy     = errors.New("index busy")
	ErrIndexReadOnly = errors.New("index read-only")
)

// answerLimit is how long a command waits for an up-to-date index. A variable
// for the tests.
var answerLimit = freshen.AnswerLimit

// OpenIndex opens <dir>/.sense/index.db. A missing file returns
// ErrIndexMissing; a present file that SQLite refuses is sorted by
// classifyOpenError. Callers translate each sentinel to the correct
// exit code.
//
// A readability probe runs between stat and sqlite.Open: if the
// file exists but cannot be opened for read (permission denied),
// that error falls through unwrapped
// so handleIndexOpenError's default branch maps it to exit 1 — a
// permission problem is not "corrupt", and the exit-4 hint
// ("rebuild with rm .sense/index.db && sense scan") would mislead the user.
//
// The caller owns the returned Adapter and must Close it.
func OpenIndex(ctx context.Context, dir string) (*sqlite.Adapter, error) {
	if dir == "" {
		dir = "."
	}
	path := filepath.Join(dir, ".sense", "index.db")
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w at %s", ErrIndexMissing, path)
		}
		return nil, fmt.Errorf("stat index: %w", err)
	}
	// Readability probe: names a permission failure before SQLite sees it.
	if f, err := os.Open(path); err != nil {
		return nil, fmt.Errorf("open index %s: %w", path, err)
	} else {
		_ = f.Close()
	}
	adapter, err := sqlite.Open(ctx, path)
	if err != nil {
		return nil, classifyOpenError(path, err)
	}
	return adapter, nil
}

// openCurrentIndex is OpenIndex for the commands that answer a question. It
// first brings the index up to date with the files, or says on stderr why the
// answer may be behind them.
//
// No update starts until done, which prints the answer: cio.Stdout keeps it
// until then, so a pager left open does not hold up the updates of others.
func openCurrentIndex(ctx context.Context, cio *IO) (adapter *sqlite.Adapter, done func(), err error) {
	adapter, err = OpenIndex(ctx, cio.Dir)
	if err != nil {
		return nil, nil, err
	}
	release := catchUp(ctx, adapter, *cio)
	stdout, answer := cio.Stdout, new(bytes.Buffer)
	cio.Stdout = answer
	return adapter, func() {
		release()
		_ = adapter.Close()
		_, _ = answer.WriteTo(stdout)
	}, nil
}

// printJSON prints the --json answer of a command, and returns its exit code.
func printJSON[T any](cio IO, command string, marshal func(T) ([]byte, error), answer T) int {
	out, err := marshal(answer)
	if err != nil {
		_, _ = fmt.Fprintf(cio.Stderr, "%s: %v\n", command, err)
		return ExitGeneralError
	}
	_, _ = fmt.Fprintln(cio.Stdout, string(out))
	return ExitSuccess
}

// catchUp updates the index if files changed, and keeps other updates away until
// release.
func catchUp(ctx context.Context, adapter *sqlite.Adapter, cio IO) (release func()) {
	ctx, cancel := context.WithTimeout(ctx, answerLimit)
	defer cancel()
	root := cmp.Or(cio.Dir, ".")
	checker := freshen.NewChecker(root, adapter)
	_, err := checker.Check(ctx)
	if err == nil {
		release, err = flock.Shared(ctx, scan.UpdateLock(filepath.Join(root, ".sense")))
	}
	if err != nil {
		_, _ = fmt.Fprintln(cio.Stderr, "sense: "+freshen.BehindNote(err, checker.Behind(), "Run 'sense scan' to catch up."))
		return func() {}
	}
	return release
}

// classifyOpenError attaches the sentinel that matches why SQLite refused the
// index. Anything it does not recognise (disk full, I/O error) stays a plain
// error: a rebuild is only suggested when the content is known to be damaged.
func classifyOpenError(path string, err error) error {
	switch {
	case sqlite.IsBusy(err):
		return fmt.Errorf("%w: %w", ErrIndexBusy, err)
	case sqlite.IsReadOnly(err):
		return fmt.Errorf("%w: %w", ErrIndexReadOnly, err)
	case sqlite.IsDamaged(err):
		return fmt.Errorf("%w: %w", ErrIndexCorrupt, err)
	default:
		return fmt.Errorf("open index %s: %w", path, err)
	}
}

// collectFileIDs walks a SymbolContext and returns the unique file
// ids referenced by the subject and every edge endpoint. Used to
// batch the follow-up file-path lookup into one query.
func CollectFileIDs(sc *model.SymbolContext) []int64 {
	seen := map[int64]struct{}{sc.File.ID: {}}
	ids := []int64{sc.File.ID}
	add := func(id int64) {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	for _, e := range sc.Outbound {
		add(e.Target.FileID)
		// The edge's own file — for an ERB view edge this is the template,
		// distinct from the (absent, NULL-source) caller symbol's file. Needed
		// so the file lookup can resolve it for view_edges and call-site snippets.
		add(e.Edge.FileID)
	}
	for _, e := range sc.Inbound {
		add(e.Target.FileID)
		add(e.Edge.FileID)
	}
	return ids
}

// CollectGraphFileIDs returns unique file IDs from a GraphResult,
// including both the root symbol context and all multi-hop layers.
func CollectGraphFileIDs(gr *model.GraphResult) []int64 {
	ids := CollectFileIDs(&gr.Root)
	seen := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		seen[id] = struct{}{}
	}
	add := func(id int64) {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	for _, layer := range gr.Layers {
		for _, e := range layer.Outbound {
			add(e.Target.FileID)
			add(e.Edge.FileID)
		}
		for _, e := range layer.Inbound {
			add(e.Target.FileID)
			add(e.Edge.FileID)
		}
	}
	return ids
}

// loadFilePaths bulk-fetches path strings for the given file ids,
// keyed for O(1) lookup in the mcpio builders. Chunked on
// SQLITE_MAX_VARIABLE_NUMBER (999) to stay safe on wide graph
// responses (a subject with hundreds of edges could otherwise hit
// the limit in one query).
func LoadFilePaths(ctx context.Context, db *sql.DB, ids []int64) (map[int64]string, error) {
	out := make(map[int64]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	const chunk = 500
	for start := 0; start < len(ids); start += chunk {
		end := start + chunk
		if end > len(ids) {
			end = len(ids)
		}
		batch := ids[start:end]
		placeholders := strings.Repeat("?,", len(batch))
		placeholders = placeholders[:len(placeholders)-1]
		q := `SELECT id, path FROM sense_files WHERE id IN (` + placeholders + `)`
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := db.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, fmt.Errorf("load file paths: %w", err)
		}
		for rows.Next() {
			var id int64
			var path string
			if err := rows.Scan(&id, &path); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan file row: %w", err)
			}
			out[id] = path
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}
