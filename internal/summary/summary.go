package summary

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/sqlite"
	"github.com/luuuc/sense/internal/version"
)

const stubSummary = "# Codebase Summary\n\nNo scan data yet. Run `sense scan` to index this codebase.\n"

const DefaultTokenBudget = 8000

const charsPerToken = 4

var (
	gemspecDescRe = regexp.MustCompile(`\.\s*(?:summary|description)\s*=\s*["']([^"']+)["']`)
	pomDescRe     = regexp.MustCompile(`<description>([^<]+)</description>`)
)

func TokenBudget() int {
	if env := os.Getenv("SENSE_SUMMARY_TOKENS"); env != "" {
		if v, err := strconv.Atoi(env); err == nil && v > 0 {
			return v
		}
	}
	return DefaultTokenBudget
}

type section struct {
	title  string
	render func(ctx context.Context, db *sql.DB) (string, error)
}

// outdatedMetaKey marks summary.md as older than the index. Its value is
// different for every mark, so that a build clears only the one it started from.
const outdatedMetaKey = "summary_outdated"

// MarkOutdated notes that the index changed since summary.md was built. A live
// update calls it instead of Generate, which would be most of its time.
func MarkOutdated(ctx context.Context, adapter *sqlite.Adapter) error {
	return adapter.WriteMeta(ctx, outdatedMetaKey, strconv.FormatInt(time.Now().UnixNano(), 10))
}

// Refresh builds summary.md again if it is marked as outdated.
func Refresh(ctx context.Context, adapter *sqlite.Adapter, senseDir, repoRoot string) error {
	mark, err := adapter.ReadMeta(ctx, outdatedMetaKey)
	if err != nil || mark == "" {
		return err
	}
	return Generate(ctx, adapter, senseDir, repoRoot)
}

// sourcesMetaKey holds what a scan last built summary.md from besides the index.
const sourcesMetaKey = "summary_sources"

// AfterScan builds summary.md, unless the scan wrote nothing and a build would
// give the file that is there: no update marked it outdated, and the scan that
// built it had this version of Sense, token budget, project description and
// commit, where the co-change links are read.
func AfterScan(ctx context.Context, adapter *sqlite.Adapter, senseDir, repoRoot, commit string, wrote bool) error {
	sum := sha256.Sum256([]byte(strings.Join([]string{version.Version, strconv.Itoa(TokenBudget()), commit, renderProject(repoRoot)}, "\x00")))
	sources := hex.EncodeToString(sum[:])
	if !wrote && current(ctx, adapter, senseDir, sources) {
		return nil
	}
	// Marked first, so that a failed build is tried again at session start.
	if err := errors.Join(MarkOutdated(ctx, adapter), Generate(ctx, adapter, senseDir, repoRoot)); err != nil {
		return err
	}
	return adapter.WriteMeta(ctx, sourcesMetaKey, sources)
}

// current reports whether summary.md is there, not marked outdated, and built
// from sources.
func current(ctx context.Context, adapter *sqlite.Adapter, senseDir, sources string) bool {
	if mark, err := adapter.ReadMeta(ctx, outdatedMetaKey); err != nil || mark != "" {
		return false
	}
	if built, err := adapter.ReadMeta(ctx, sourcesMetaKey); err != nil || built != sources {
		return false
	}
	file, err := os.Stat(filepath.Join(senseDir, "summary.md"))
	return err == nil && file.Mode().IsRegular()
}

// StoreDescription saves the project's description, which sense_status shows.
func StoreDescription(ctx context.Context, adapter *sqlite.Adapter, repoRoot string) error {
	desc := renderProject(repoRoot)
	if desc == "" {
		return nil
	}
	return adapter.WriteMeta(ctx, "project_description", desc)
}

// Generate builds summary.md. When any part fails, or ctx ends, it returns the
// error and leaves the file as it was.
func Generate(ctx context.Context, adapter *sqlite.Adapter, senseDir, repoRoot string) error {
	mark, err := adapter.ReadMeta(ctx, outdatedMetaKey)
	if err != nil {
		return err
	}
	content, err := render(ctx, adapter, repoRoot)
	if err != nil {
		return err
	}
	if err := replaceFile(senseDir, "summary.md", content); err != nil {
		return err
	}
	_, err = adapter.DB().ExecContext(ctx, `DELETE FROM sense_meta WHERE key = ? AND value = ?`, outdatedMetaKey, mark)
	return err
}

// replaceFile swaps dir/name for a file with the given content, so that a
// reader sees either the old file or the whole new one.
func replaceFile(dir, name, content string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, name+".tmp.*")
	if err != nil {
		return err
	}
	_, err = tmp.WriteString(content)
	err = errors.Join(err, tmp.Chmod(0o644), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// render returns the text of summary.md, within the token budget.
func render(ctx context.Context, adapter *sqlite.Adapter, repoRoot string) (string, error) {
	db := adapter.DB()
	var fileCount int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sense_files").Scan(&fileCount); err != nil {
		return "", err
	}
	if fileCount == 0 {
		return stubSummary, nil
	}

	budget := TokenBudget() * charsPerToken

	sections := []section{
		{"Fingerprint", renderFingerprint},
		{"Project", func(_ context.Context, _ *sql.DB) (string, error) {
			return renderProject(repoRoot), nil
		}},
		{"Quick Orientation", renderQuickOrientation},
		{"Main Areas", renderMainAreas},
		{"Key Abstractions", func(ctx context.Context, _ *sql.DB) (string, error) {
			return renderKeyAbstractions(ctx, adapter)
		}},
		{"Reading Path", renderReadingPath},
		{"Known Noise", renderKnownNoise},
	}

	var parts []string
	header := fmt.Sprintf("<!-- generated by sense %s at %s -->\n# Codebase Summary\n",
		version.Version, time.Now().UTC().Format(time.RFC3339))
	used := len(header)
	parts = append(parts, header)

	var omitted []string
	for i, s := range sections {
		body, err := s.render(ctx, db)
		if err != nil {
			return "", fmt.Errorf("summary section %s: %w", s.title, err)
		}
		if body == "" {
			continue
		}
		block := fmt.Sprintf("\n## %s\n\n%s\n", s.title, body)
		if used+len(block) > budget {
			remaining := budget - used
			if remaining > 80 {
				block = block[:remaining-20] + "\n\n*(truncated)*\n"
				parts = append(parts, block)
			}
			omitted = append(omitted, s.title)
			for _, s2 := range sections[i+1:] {
				omitted = append(omitted, s2.title)
			}
			break
		}
		parts = append(parts, block)
		used += len(block)
	}

	if len(omitted) > 0 {
		footer := fmt.Sprintf("\n---\n*Omitted sections (use Sense tools for details): %s*\n",
			strings.Join(omitted, ", "))
		parts = append(parts, footer)
	}

	return strings.Join(parts, ""), nil
}

func renderFingerprint(ctx context.Context, db *sql.DB) (string, error) {
	var files, symbols, edges int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sense_files").Scan(&files); err != nil {
		return "", err
	}
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sense_symbols").Scan(&symbols); err != nil {
		return "", err
	}
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sense_edges").Scan(&edges); err != nil {
		return "", err
	}

	langs, err := queryLanguages(ctx, db)
	if err != nil {
		return "", err
	}

	sort.Slice(langs, func(i, j int) bool { return langs[i].symbols > langs[j].symbols })

	primary := ""
	if len(langs) > 0 {
		primary = langs[0].name
	}

	frameworks, err := queryFrameworks(ctx, db)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s project", capitalize(primary))
	if len(frameworks) > 0 {
		fmt.Fprintf(&b, " (%s)", strings.Join(frameworks, ", "))
	}
	fmt.Fprintf(&b, ". %d files, %d symbols, %d edges.", files, symbols, edges)

	if len(langs) > 1 {
		langStrs := make([]string, len(langs))
		for i, l := range langs {
			langStrs[i] = fmt.Sprintf("%s (%d)", l.name, l.symbols)
		}
		fmt.Fprintf(&b, "\nLanguages: %s.", strings.Join(langStrs, ", "))
	}

	return b.String(), nil
}

const (
	maxReadmeBytes = 64 * 1024
	maxReadmeLines = 200
	maxDescBytes   = 300
)

func readStructuredDescription(repoRoot string) string {
	// package.json
	if data, err := os.ReadFile(filepath.Join(repoRoot, "package.json")); err == nil {
		var pkg map[string]interface{}
		if err := json.Unmarshal(data, &pkg); err == nil {
			if desc, ok := pkg["description"].(string); ok && desc != "" {
				if len(desc) > maxDescBytes {
					return truncateUTF8(desc, maxDescBytes-3) + "..."
				}
				return desc
			}
		}
	}

	// Cargo.toml
	if desc := scanTOMLValue(filepath.Join(repoRoot, "Cargo.toml"), "[package]", "description"); desc != "" {
		return desc
	}

	// pyproject.toml
	if desc := scanTOMLValue(filepath.Join(repoRoot, "pyproject.toml"), "[project]", "description"); desc != "" {
		return desc
	}

	// setup.cfg
	if desc := scanINIValue(filepath.Join(repoRoot, "setup.cfg"), "metadata", "description"); desc != "" {
		return desc
	}

	// *.gemspec
	if matches, _ := filepath.Glob(filepath.Join(repoRoot, "*.gemspec")); len(matches) > 0 {
		if data, err := os.ReadFile(matches[0]); err == nil {
			if m := gemspecDescRe.FindSubmatch(data); m != nil {
				return string(m[1])
			}
		}
	}

	// pom.xml
	if data, err := os.ReadFile(filepath.Join(repoRoot, "pom.xml")); err == nil {
		if m := pomDescRe.FindSubmatch(data); m != nil {
			return string(m[1])
		}
	}

	return ""
}

func scanTOMLValue(path, section, key string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	inSection := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == section {
			inSection = true
			continue
		}
		if inSection && strings.HasPrefix(trimmed, "[") {
			break
		}
		if inSection {
			prefix := key + " = "
			if strings.HasPrefix(trimmed, prefix) {
				val := strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
				val = strings.Trim(val, `"`)
				val = strings.Trim(val, `'`)
				if len(val) > maxDescBytes {
					val = truncateUTF8(val, maxDescBytes-3) + "..."
				}
				return val
			}
		}
	}
	return ""
}

func scanINIValue(path, section, key string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	inSection := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "["+section+"]" {
			inSection = true
			continue
		}
		if inSection && strings.HasPrefix(trimmed, "[") {
			break
		}
		if inSection {
			prefix := key + " = "
			if strings.HasPrefix(trimmed, prefix) {
				val := strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
				if len(val) > maxDescBytes {
					val = truncateUTF8(val, maxDescBytes-3) + "..."
				}
				return val
			}
		}
	}
	return ""
}

func renderProject(repoRoot string) string {
	if repoRoot == "" {
		return ""
	}
	if desc := readStructuredDescription(repoRoot); desc != "" {
		return desc
	}
	f, err := os.Open(filepath.Join(repoRoot, "README.md"))
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxReadmeBytes))
	if err != nil {
		return ""
	}
	lines := strings.SplitN(string(data), "\n", maxReadmeLines+1)
	if len(lines) > maxReadmeLines {
		lines = lines[:maxReadmeLines]
	}

	var para []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if len(para) > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(trimmed, "[![") || strings.HasPrefix(trimmed, "![") ||
			strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "<") {
			if len(para) > 0 {
				break
			}
			continue
		}
		para = append(para, trimmed)
	}
	if len(para) == 0 {
		return ""
	}
	desc := strings.Join(para, " ")
	if len(desc) > maxDescBytes {
		desc = truncateUTF8(desc, maxDescBytes-3) + "..."
	}
	return desc
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

func renderMainAreas(ctx context.Context, db *sql.DB) (string, error) {
	rows, err := db.QueryContext(ctx, `SELECT f.path, s.kind, COUNT(s.id)
		FROM sense_files f
		JOIN sense_symbols s ON s.file_id = f.id
		GROUP BY f.path, s.kind`)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()

	type nsData struct {
		total int
		kinds map[string]int
	}
	areas := make(map[string]*nsData)
	for rows.Next() {
		var fpath, kind string
		var n int
		if err := rows.Scan(&fpath, &kind, &n); err != nil {
			return "", err
		}
		ns := namespacePrefixFromPath(fpath)
		d, ok := areas[ns]
		if !ok {
			d = &nsData{kinds: make(map[string]int)}
			areas[ns] = d
		}
		d.total += n
		d.kinds[kind] += n
	}
	if err := rows.Err(); err != nil {
		return "", err
	}

	type nsEntry struct {
		name    string
		symbols int
		desc    string
	}
	entries := make([]nsEntry, 0, len(areas))
	for name, d := range areas {
		entries = append(entries, nsEntry{name, d.total, dominantKindDesc(d.kinds)})
	}
	slices.SortFunc(entries, func(a, b nsEntry) int {
		return cmp.Or(cmp.Compare(b.symbols, a.symbols), cmp.Compare(a.name, b.name))
	})

	if len(entries) > 8 {
		entries = entries[:8]
	}

	var b strings.Builder
	b.WriteString("*Explore any area: `sense_conventions domain=\"...\"` or `sense_search query=\"...\"`*\n")
	for _, e := range entries {
		fmt.Fprintf(&b, "- `%s/` — %s (%d symbols)\n", e.name, e.desc, e.symbols)
	}
	return b.String(), nil
}

func dominantKindDesc(kinds map[string]int) string {
	if len(kinds) == 0 {
		return "code"
	}
	best := ""
	bestN := 0
	for k, n := range kinds {
		if n > bestN || n == bestN && k < best {
			best = k
			bestN = n
		}
	}
	switch best {
	case "function":
		return "functions"
	case "method":
		return "methods"
	case "class":
		return "classes"
	case "module":
		return "modules"
	case "type":
		return "types"
	case "interface":
		return "interfaces"
	case "constant":
		return "constants"
	default:
		return best + "s"
	}
}

func renderKeyAbstractions(ctx context.Context, adapter *sqlite.Adapter) (string, error) {
	results, err := adapter.TopSymbolsByReach(ctx, "", 8)
	if err != nil {
		return "", err
	}
	if len(results) == 0 {
		return "", nil
	}

	var b strings.Builder
	b.WriteString("*Drill into any symbol: `sense_graph symbol=\"...\"` or `sense_blast symbol=\"...\"`*\n")
	for _, ks := range results {
		if ks.Snippet != "" {
			fmt.Fprintf(&b, "- `%s` (%s) — %d file refs — `%s`\n", ks.Qualified, ks.Kind, ks.RefFiles, ks.Snippet)
		} else {
			fmt.Fprintf(&b, "- `%s` (%s) — %d file refs\n", ks.Qualified, ks.Kind, ks.RefFiles)
		}
	}
	return b.String(), nil
}

func renderReadingPath(ctx context.Context, db *sql.DB) (string, error) {
	rows, err := db.QueryContext(ctx, `SELECT s.name, f.path
		FROM sense_symbols s
		JOIN sense_files f ON f.id = s.file_id
		WHERE s.name IN ('main', 'Main') AND s.kind = 'function'
		  AND f.path NOT LIKE '%testdata%'
		  AND f.path NOT LIKE '%fixture%'
		  AND f.path NOT LIKE '%example%'
		LIMIT 5`)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()

	var entries []string
	idx := 1
	for rows.Next() {
		var name, file string
		if err := rows.Scan(&name, &file); err != nil {
			return "", err
		}
		entries = append(entries, fmt.Sprintf("%d. `%s` — %s entry", idx, file, name))
		idx++
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return "", nil
	}
	entries = append(entries, "\n*Next: `sense_search query=\"entry point\"` or `sense_conventions` for project patterns*")
	return strings.Join(entries, "\n") + "\n", nil
}

func renderKnownNoise(ctx context.Context, db *sql.DB) (string, error) {
	noisePatterns := []struct {
		like string
		desc string
	}{
		{"%testdata%", "contains test fixture code; ignore for architecture"},
		{"%fixture%", "contains test fixtures; ignore for architecture"},
		{"%vendor%", "vendored dependencies; ignore for architecture"},
		{"%generated%", "generated code; ignore for architecture"},
		{"%example%", "example code; not part of core architecture"},
	}

	seen := make(map[string]bool)
	var b strings.Builder
	for _, p := range noisePatterns {
		var count int
		err := db.QueryRowContext(ctx,
			`SELECT COUNT(DISTINCT f.path) FROM sense_files f WHERE f.path LIKE ?`, p.like).Scan(&count)
		if err != nil {
			return "", err
		}
		if count > 0 {
			prefix, err := longestNoisePrefix(ctx, db, p.like)
			if err != nil {
				return "", err
			}
			if seen[prefix] {
				continue
			}
			seen[prefix] = true
			fmt.Fprintf(&b, "- `%s` — %s (%d files)\n", prefix, p.desc, count)
		}
	}
	return b.String(), nil
}

func longestNoisePrefix(ctx context.Context, db *sql.DB, like string) (string, error) {
	fallback := strings.Trim(like, "%")
	paths, err := sqlite.Column[string](ctx, db,
		`SELECT f.path FROM sense_files f WHERE f.path LIKE ? ORDER BY f.path LIMIT 20`, like)
	if err != nil || len(paths) == 0 {
		return fallback, err
	}

	prefix := filepath.Dir(paths[0])
	for _, p := range paths[1:] {
		prefix = commonPrefix(prefix, filepath.Dir(p))
	}
	if prefix == "" || prefix == "." {
		return fallback, nil
	}
	return prefix + "/", nil
}

type langEntry struct {
	name    string
	symbols int
}

func queryLanguages(ctx context.Context, db *sql.DB) ([]langEntry, error) {
	rows, err := db.QueryContext(ctx, `SELECT f.language, COUNT(s.id)
		FROM sense_files f
		JOIN sense_symbols s ON s.file_id = f.id
		WHERE f.language != ''
		GROUP BY f.language
		ORDER BY COUNT(s.id) DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []langEntry
	for rows.Next() {
		var lang string
		var n int
		if err := rows.Scan(&lang, &n); err != nil {
			return nil, err
		}
		out = append(out, langEntry{lang, n})
	}
	return out, rows.Err()
}

func queryFrameworks(ctx context.Context, db *sql.DB) ([]string, error) {
	vals, err := sqlite.Column[string](ctx, db, `SELECT value FROM sense_meta WHERE key = 'frameworks'`)
	if err != nil || len(vals) == 0 {
		return nil, err
	}
	var out []string
	if err := json.Unmarshal([]byte(vals[0]), &out); err != nil {
		return nil, nil // a value this version cannot read is only left out
	}
	return out, nil
}

func namespacePrefixFromPath(p string) string {
	first, rest, ok := strings.Cut(p, "/")
	if !ok {
		return "."
	}
	if second, _, ok := strings.Cut(rest, "/"); ok {
		return first + "/" + second
	}
	return first
}

func commonPrefix(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	s := a[:i]
	if last := strings.LastIndex(s, "/"); last >= 0 {
		return s[:last]
	}
	return s
}

func capitalize(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError || size == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

func renderQuickOrientation(ctx context.Context, db *sql.DB) (string, error) {
	var b strings.Builder
	for _, part := range []func(context.Context, *sql.DB) (string, error){renderEntryPoints, renderHubSymbols, renderTestStructure} {
		s, err := part(ctx, db)
		if err != nil {
			return "", err
		}
		b.WriteString(s)
	}
	return b.String(), nil
}

func renderEntryPoints(ctx context.Context, db *sql.DB) (string, error) {
	// NB: unlike renderHubSymbols, this does not confidence-filter its edges yet;
	// its dominant noise source is build-artifact symbols (minified JS bundles),
	// addressed at the scanner layer, not here.
	rows, err := db.QueryContext(ctx, `
		WITH outgoing AS (
			SELECT source_id, COUNT(*) AS cnt
			FROM sense_edges WHERE kind IN ('calls', 'references')
			GROUP BY source_id
		),
		incoming AS (
			SELECT DISTINCT target_id FROM sense_edges
			WHERE kind IN ('calls', 'references')
		)
		SELECT s.qualified, f.path, s.line_start
		FROM sense_symbols s
		JOIN sense_files f ON f.id = s.file_id
		JOIN outgoing o ON o.source_id = s.id
		WHERE s.id NOT IN (SELECT target_id FROM incoming)
		  AND o.cnt >= 1
		ORDER BY o.cnt DESC
		LIMIT 5`)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()

	var entries []string
	for rows.Next() {
		var qual, file string
		var line int
		if err := rows.Scan(&qual, &file, &line); err != nil {
			return "", err
		}
		entries = append(entries, fmt.Sprintf("`%s` (%s:%d)", qual, file, line))
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return "", nil
	}
	return fmt.Sprintf("- Entry points: %s\n", strings.Join(entries, ", ")), nil
}

func renderHubSymbols(ctx context.Context, db *sql.DB) (string, error) {
	// Count only edges at or above blast's traversal floor. Bare-name
	// collision guesses (ConfidenceNameCollision, 0.3) are deliberately below
	// it so impact analysis ignores them; counting them here manufactured
	// nonsense hubs (a generic `get`/`patch`/`items` collecting thousands of
	// unresolved-receiver `.get()` calls), contradicting what blast/graph show.
	rows, err := db.QueryContext(ctx, `
		SELECT s.qualified, COUNT(e.id) as callers
		FROM sense_symbols s
		JOIN sense_edges e ON e.target_id = s.id
		WHERE e.kind IN ('calls', 'references')
		  AND e.confidence >= ?
		GROUP BY s.id
		ORDER BY callers DESC
		LIMIT 5`, extract.ConfidenceUnresolved)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()

	var hubs []string
	for rows.Next() {
		var qual string
		var count int
		if err := rows.Scan(&qual, &count); err != nil {
			return "", err
		}
		hubs = append(hubs, fmt.Sprintf("`%s` (%d callers)", qual, count))
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(hubs) == 0 {
		return "", nil
	}
	return fmt.Sprintf("- Hub symbols: %s\n", strings.Join(hubs, ", ")), nil
}

func renderTestStructure(ctx context.Context, db *sql.DB) (string, error) {
	testPaths, err := sqlite.Column[string](ctx, db, `
		SELECT f.path FROM sense_files f
		WHERE f.path LIKE '%_test.%'
		   OR f.path LIKE '%.test.%'
		   OR f.path LIKE '%/test/%'
		   OR f.path LIKE '%/tests/%'
		   OR f.path LIKE '%/spec/%'
		ORDER BY f.path
		LIMIT 100`)
	if err != nil {
		return "", err
	}
	if len(testPaths) == 0 {
		return "", nil
	}
	dirs := map[string]int{}
	for _, p := range testPaths {
		dirs[filepath.Dir(p)]++
	}
	dirNames := make([]string, 0, len(dirs))
	for d := range dirs {
		dirNames = append(dirNames, d)
	}
	sort.Strings(dirNames)
	if len(dirNames) > 3 {
		dirNames = dirNames[:3]
	}
	return fmt.Sprintf("- Test structure: %d test files in %s\n", len(testPaths), strings.Join(dirNames, ", ")), nil
}
