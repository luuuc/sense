package scan

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/luuuc/sense/internal/index"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

const (
	gitTimeout   = 2 * time.Second
	minCoChanges = 3
	maxCommits   = 1000
	historySince = "6 months ago"
)

// extractTemporalCoupling derives temporal edges from git co-change history.
// No-op if git is absent or the git log exceeds gitTimeout.
func (h *harness) extractTemporalCoupling() error {
	ctx, cancel := context.WithTimeout(h.ctx, gitTimeout)
	defer cancel()

	if !gitPresent(ctx, h.root) {
		return nil
	}

	commits, err := parseGitLog(ctx, h.root)
	if err != nil {
		if ctx.Err() != nil {
			_, _ = fmt.Fprintf(h.warn, "warn: git log timed out, skipping temporal coupling\n")
		}
		return nil
	}

	indexedFiles, err := h.indexedFilePaths()
	if err != nil {
		return err
	}
	if len(indexedFiles) == 0 {
		return nil
	}

	pairs, fileCounts := countCoChanges(commits, indexedFiles)
	significant := significantPairs(pairs)
	if len(significant) == 0 {
		return nil
	}

	// Only the files of a pair get a link, so only they need a symbol.
	paired := map[string]bool{}
	for _, pk := range significant {
		paired[pk.a], paired[pk.b] = true, true
	}
	repSymbols, err := h.representativeSymbols(paired)
	if err != nil {
		return err
	}

	if err := h.clearTemporalEdges(); err != nil {
		return err
	}

	written, err := h.writeTemporalEdges(significant, repSymbols, pairs, fileCounts)
	if err != nil {
		return fmt.Errorf("temporal coupling: %w", err)
	}
	if written > 0 {
		h.edges += written
	}
	return nil
}

// significantPairs returns the co-change pairs that met the minCoChanges
// threshold, sorted deterministically so the temporal edge set is stable across
// runs regardless of map iteration order.
func significantPairs(pairs map[pairKey]int) []pairKey {
	var significant []pairKey
	for pair, count := range pairs {
		if count < minCoChanges {
			continue
		}
		significant = append(significant, pair)
	}
	sort.Slice(significant, func(i, j int) bool {
		if significant[i].a != significant[j].a {
			return significant[i].a < significant[j].a
		}
		return significant[i].b < significant[j].b
	})
	return significant
}

// writeTemporalEdges writes both directions of each significant co-change pair
// as temporal edges in one transaction, skipping pairs whose representative
// symbol is missing on either side.
func (h *harness) writeTemporalEdges(significant []pairKey, repSymbols map[string]model.Symbol, pairs map[pairKey]int, fileCounts map[string]int) (int, error) {
	var written int
	err := h.idx.InTx(h.ctx, func() error {
		edgeStmt, serr := h.idx.PrepareEdgeStmt(h.ctx)
		if serr != nil {
			return serr
		}
		defer func() { _ = edgeStmt.Close() }()

		for _, pk := range significant {
			symA, okA := repSymbols[pk.a]
			symB, okB := repSymbols[pk.b]
			if !okA || !okB {
				continue
			}

			coCount := pairs[pk]
			maxChanges := fileCounts[pk.a]
			if fileCounts[pk.b] > maxChanges {
				maxChanges = fileCounts[pk.b]
			}
			strength := float64(coCount) / float64(maxChanges)

			n, werr := writeTemporalPair(h.ctx, edgeStmt, symA, symB, coCount, strength)
			if werr != nil {
				return werr
			}
			written += n
		}
		return nil
	})
	return written, err
}

// writeTemporalPair writes the two directed temporal edges for one co-changing
// symbol pair. The edge Line field stores the co-change count (not a source line
// number), as the temporal reader documents.
func writeTemporalPair(ctx context.Context, edgeStmt *sql.Stmt, symA, symB model.Symbol, coCount int, strength float64) (int, error) {
	var written int
	for _, dir := range []struct{ src, tgt model.Symbol }{
		{symA, symB},
		{symB, symA},
	} {
		srcID := dir.src.ID
		coChanges := coCount
		edge := &model.Edge{
			SourceID:   &srcID,
			TargetID:   dir.tgt.ID,
			Kind:       model.EdgeTemporal,
			FileID:     dir.src.FileID,
			Line:       &coChanges,
			Confidence: strength,
		}
		if werr := sqlite.ExecEdgeStmt(ctx, edgeStmt, edge); werr != nil {
			return written, fmt.Errorf("write temporal edge: %w", werr)
		}
		written++
	}
	return written, nil
}

// gitPresent checks whether the root is inside a git repository.
func gitPresent(ctx context.Context, root string) bool {
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--git-dir")
	cmd.Dir = root
	return cmd.Run() == nil
}

// headCommit returns the commit the co-change links are read at, or nothing
// outside a git repository.
func headCommit(ctx context.Context, root string) string {
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "HEAD")
	cmd.Dir = root
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}

// parseGitLog runs git log and returns a list of commits, each with its
// set of changed file paths (relative to the repo root).
func parseGitLog(ctx context.Context, root string) ([][]string, error) {
	cmd := exec.CommandContext(ctx, "git", "log",
		"--name-only",
		"--no-merges",
		"--pretty=format:%H",
		"--since="+historySince,
		fmt.Sprintf("--max-count=%d", maxCommits),
	)
	cmd.Dir = root

	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}

	return parseGitLogOutput(out), nil
}

// parseGitLogOutput parses the raw output of git log --name-only into
// a slice of commits, each being a slice of file paths.
func parseGitLogOutput(data []byte) [][]string {
	var commits [][]string
	var current []string
	inCommit := false

	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if len(line) == 40 && isHexString(line) {
			if inCommit && len(current) > 0 {
				commits = append(commits, current)
			}
			current = nil
			inCommit = true
			continue
		}
		if inCommit {
			current = append(current, line)
		}
	}
	if inCommit && len(current) > 0 {
		commits = append(commits, current)
	}
	return commits
}

func isHexString(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

type pairKey struct {
	a, b string
}

func makePairKey(a, b string) pairKey {
	if a > b {
		a, b = b, a
	}
	return pairKey{a, b}
}

// countCoChanges counts how many commits each file pair co-appeared in.
// Only counts pairs where both files are indexed and in different directories.
// Also returns per-file total change counts.
//
// A pair cannot reach minCoChanges unless each of its files changed that
// often, so the rest are left out of the pairing: one commit that touches
// every file of the repo (an import, a one-commit clone) would otherwise
// pair them all.
func countCoChanges(commits [][]string, indexed map[string]bool) (map[pairKey]int, map[string]int) {
	pairs := map[pairKey]int{}
	fileCounts := map[string]int{}

	for _, files := range commits {
		for _, f := range files {
			if indexed[f] {
				fileCounts[f]++
			}
		}
	}
	for _, files := range commits {
		var relevant []string
		for _, f := range files {
			if fileCounts[f] >= minCoChanges {
				relevant = append(relevant, f)
			}
		}
		for i := 0; i < len(relevant); i++ {
			for j := i + 1; j < len(relevant); j++ {
				if filepath.Dir(relevant[i]) == filepath.Dir(relevant[j]) {
					continue
				}
				pairs[makePairKey(relevant[i], relevant[j])]++
			}
		}
	}
	return pairs, fileCounts
}

// indexedFilePaths returns the set of file paths currently in the index.
func (h *harness) indexedFilePaths() (map[string]bool, error) {
	paths, err := h.idx.FilePaths(h.ctx)
	if err != nil {
		return nil, fmt.Errorf("temporal coupling: list files: %w", err)
	}
	m := make(map[string]bool, len(paths))
	for _, p := range paths {
		m[p] = true
	}
	return m, nil
}

// representativeSymbols maps each file path to its "most important" symbol.
// Preference: first class/module-level symbol, then highest connectivity.
func (h *harness) representativeSymbols(indexed map[string]bool) (map[string]model.Symbol, error) {
	db := h.idx.DB()
	ctx := h.ctx

	connectivity := map[int64]int{}
	rows, err := db.QueryContext(ctx, `
		SELECT source_id, COUNT(*) FROM sense_edges
		WHERE source_id IS NOT NULL AND kind != 'temporal'
		GROUP BY source_id`)
	if err != nil {
		return nil, fmt.Errorf("temporal coupling: load outbound connectivity: %w", err)
	}
	for rows.Next() {
		var id int64
		var cnt int
		if err := rows.Scan(&id, &cnt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		connectivity[id] += cnt
	}
	_ = rows.Close()

	rows, err = db.QueryContext(ctx, `
		SELECT target_id, COUNT(*) FROM sense_edges
		WHERE kind != 'temporal'
		GROUP BY target_id`)
	if err != nil {
		return nil, fmt.Errorf("temporal coupling: load inbound connectivity: %w", err)
	}
	for rows.Next() {
		var id int64
		var cnt int
		if err := rows.Scan(&id, &cnt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		connectivity[id] += cnt
	}
	_ = rows.Close()

	result := map[string]model.Symbol{}

	fileIDs := map[string]int64{}
	frows, err := db.QueryContext(ctx, `SELECT id, path FROM sense_files`)
	if err != nil {
		return nil, fmt.Errorf("temporal coupling: load file IDs: %w", err)
	}
	for frows.Next() {
		var id int64
		var path string
		if err := frows.Scan(&id, &path); err != nil {
			_ = frows.Close()
			return nil, err
		}
		if indexed[path] {
			fileIDs[path] = id
		}
	}
	_ = frows.Close()

	for path, fid := range fileIDs {
		symbols, err := h.idx.Query(h.ctx, index.Filter{FileID: fid})
		if err != nil {
			return nil, fmt.Errorf("temporal coupling: query symbols for %s: %w", path, err)
		}
		if len(symbols) == 0 {
			continue
		}
		rep := pickRepresentative(symbols, connectivity)
		result[path] = rep
	}
	return result, nil
}

var classLevelKinds = map[model.SymbolKind]bool{
	"class": true, "module": true, "interface": true, "trait": true,
}

// pickRepresentative selects the best symbol to represent a file in
// temporal coupling edges. Prefers class/module-level symbols, then
// falls back to highest connectivity.
func pickRepresentative(symbols []model.Symbol, connectivity map[int64]int) model.Symbol {
	var bestClass *model.Symbol
	var bestClassConn int
	var bestAny *model.Symbol
	var bestAnyConn int

	for i := range symbols {
		s := &symbols[i]
		conn := connectivity[s.ID]
		if classLevelKinds[s.Kind] {
			if bestClass == nil || conn > bestClassConn || (conn == bestClassConn && declaredBefore(s, bestClass)) {
				bestClass = s
				bestClassConn = conn
			}
		}
		if bestAny == nil || conn > bestAnyConn || (conn == bestAnyConn && declaredBefore(s, bestAny)) {
			bestAny = s
			bestAnyConn = conn
		}
	}

	if bestClass != nil {
		return *bestClass
	}
	return *bestAny
}

// declaredBefore orders two symbols of one file by line, then name.
func declaredBefore(a, b *model.Symbol) bool {
	if a.LineStart != b.LineStart {
		return a.LineStart < b.LineStart
	}
	return a.Qualified < b.Qualified
}

// clearTemporalEdges removes all existing temporal edges before re-computing.
func (h *harness) clearTemporalEdges() error {
	_, err := h.idx.DB().ExecContext(h.ctx,
		`DELETE FROM sense_edges WHERE kind = 'temporal'`)
	if err != nil {
		return fmt.Errorf("temporal coupling: clear old edges: %w", err)
	}
	return nil
}
