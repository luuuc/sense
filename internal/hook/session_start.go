package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/luuuc/sense/internal/freshen"
	"github.com/luuuc/sense/internal/sqlite"
	"github.com/luuuc/sense/internal/summary"
)

// reconcileTimeout bounds the session-start catch-up and the summary together,
// so that neither can blow the hook's overall timeout.
const reconcileTimeout = 4 * time.Second

// maxCatchUpFiles is how many changed files the hook indexes, few enough to end
// within reconcileTimeout on a repo of 15,000 files. The first Sense call does
// more, and takes the time it needs.
const maxCatchUpFiles = 20

func formatScanAge(lastScan string, now time.Time) string {
	t, err := time.Parse(time.RFC3339Nano, lastScan)
	if err != nil {
		return "unknown"
	}
	age := now.Sub(t).Truncate(time.Minute)
	if age < time.Minute {
		return "just now"
	}
	return fmt.Sprintf("%s ago", age)
}

// freshnessText says what a check left of the index: err is what cut it short,
// behind how many files the index may lack, -1 when unknown.
func freshnessText(err error, behind int) string {
	switch {
	case err == nil:
		return "Index is current."
	case behind > 0:
		return fmt.Sprintf("Index is up to %d file(s) behind; the first Sense call catches up.", behind)
	default:
		return "Index may be behind the files; the first Sense call catches up."
	}
}

// indexBuildingMessage tells an agent that started before the first scan
// finished that the Sense tools are coming, so it neither waits on them nor
// writes them off.
const indexBuildingMessage = "The Sense index for this repo is still being built: the first `sense scan` has not finished. " +
	"Until it does, the Sense tools answer that the index is being built. Use grep and file reads for now and try Sense again in a minute."

// runSessionStart runs the session-start hook. Unlike the other hooks it does
// not stay silent without an index: an agent starting before the first scan
// finishes is told the index is being built.
func runSessionStart(dir string, stdin io.Reader, stdout io.Writer) {
	if _, err := os.Stat(indexPath(dir)); errors.Is(err, fs.ErrNotExist) {
		writeResult(stdout, &messageResponse{Message: indexBuildingMessage})
		return
	}
	silentRun(dir, stdin, stdout, handleSessionStart)
}

func handleSessionStart(ctx context.Context, _ json.RawMessage, adapter *sqlite.Adapter, dir string) (any, error) {
	// A scan creates the index file as it starts; only a finished scan
	// stamps it. Until then the index is partial and the server waits.
	if !adapter.ScanComplete(ctx) {
		return &messageResponse{Message: indexBuildingMessage}, nil
	}
	// Catch up with what changed since the last session, so that the summary and
	// the first query are current. A large change is left to that query.
	rctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	checker := freshen.NewChecker(dir, adapter)
	checker.MaxFiles = maxCatchUpFiles
	_, checkErr := checker.Check(rctx)

	db := adapter.DB()
	var symbolCount, edgeCount int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sense_symbols`).Scan(&symbolCount); err != nil {
		return nil, err
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sense_edges`).Scan(&edgeCount); err != nil {
		return nil, err
	}

	if symbolCount == 0 {
		return nil, nil
	}

	// Updates only mark the summary as outdated. It is built here, in what is
	// left of the time. If that fails, the old one is shown.
	senseDir := filepath.Join(dir, ".sense")
	_ = summary.Refresh(rctx, adapter, senseDir, dir)

	rows, err := db.QueryContext(ctx, `SELECT DISTINCT language FROM sense_files WHERE language != '' ORDER BY language`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var langs []string
	for rows.Next() {
		var lang string
		if err := rows.Scan(&lang); err != nil {
			return nil, err
		}
		langs = append(langs, lang)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var lastScanStr string
	row := db.QueryRowContext(ctx, `SELECT MAX(indexed_at) FROM sense_files`)
	if err := row.Scan(&lastScanStr); err != nil || lastScanStr == "" {
		lastScanStr = ""
	}

	scanAge := "unknown"
	if lastScanStr != "" {
		scanAge = formatScanAge(lastScanStr, time.Now())
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Sense index: %d symbols, %d edges, %d languages (%s). Last scan: %s. %s\n",
		symbolCount, edgeCount, len(langs), strings.Join(langs, ", "), scanAge, freshnessText(checkErr, checker.Behind()))
	// A light, task-layer hint — NOT an imperative gate. The Sense tools are
	// pre-loaded (alwaysLoad in .mcp.json), so there is no ToolSearch hop to
	// require and nothing to "load first". We just point at the resolved code
	// map and let the model reach for it; grep/ls stay available for the cases
	// where they genuinely fit.
	sb.WriteString("A resolved code map for this repo is already loaded: sense_search, sense_graph, sense_blast, sense_conventions are callable now (no setup call needed).\n")
	sb.WriteString("For structural questions — who calls X, what breaks if X changes, how symbols relate, what conventions to follow — these are faster and more complete than grep/glob/file-walking.\n")
	sb.WriteString("Index health was verified at session start, so there is no need to call sense_status.")

	if text, err := os.ReadFile(filepath.Join(senseDir, "summary.md")); err == nil && len(bytes.TrimSpace(text)) > 0 {
		sb.WriteString("\n\n--- Codebase Summary ---\n")
		sb.Write(text)
		if !bytes.HasSuffix(text, []byte("\n")) {
			sb.WriteByte('\n')
		}
		sb.WriteString("--- End Summary ---")
	}

	return &messageResponse{Message: sb.String()}, nil
}
