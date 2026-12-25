package scan

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
	"golang.org/x/sync/errgroup"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/sqlite"
)

// parseOpts controls how parseFileCore reports warnings and obtains a
// tree-sitter parser.
type parseOpts struct {
	ctx           context.Context
	maxFileSizeKB int
	warnf         func(warningKind, string, ...any)
	parserFor     func(extract.Extractor) (*sitter.Parser, bool)
}

// parseFileCore is the shared parse+extract body. Returns nil for files
// that should be skipped (unknown language, read/parse/extract failure,
// or when skip returns true for the computed hash). Generated files return
// a sentinel result with Generated set — before the hash skip, so a
// previously-indexed generated file is still evicted rather than kept as a
// cached row.
func parseFileCore(po parseOpts, path, rel string, skip func(hash string) bool) *fileResult {
	ext := strings.ToLower(filepath.Ext(path))
	ex := extract.ForExtension(ext)
	if ex == nil {
		return nil
	}

	if skipForSize(po, path, rel) {
		return unindexed(ex, path, &fileResult{Rel: rel, Oversize: true})
	}

	if po.ctx.Err() != nil {
		return nil
	}

	source, err := os.ReadFile(path)
	if err != nil {
		po.warnf(warnMetaError, "%s (%v)", rel, err)
		return nil
	}

	if isGeneratedSource(source) {
		return unindexed(ex, path, &fileResult{Rel: rel, Generated: true})
	}

	newHash := hashSource(source)
	if skip(newHash) {
		return nil
	}

	collected := &collector{}
	parseErrors := false

	if raw, ok := ex.(extract.RawExtractor); ok {
		if err := safeExtractRaw(raw, source, rel, collected); err != nil {
			po.warnf(warnParseFailed, "%s (%v)", rel, err)
			return nil
		}
	} else {
		parser, owned := po.parserFor(ex)
		if parser == nil {
			return nil
		}
		if owned {
			defer parser.Close()
		}

		tree := parser.Parse(source, nil)
		if tree == nil {
			po.warnf(warnParseFailed, "%s (nil parse tree)", rel)
			return nil
		}
		defer tree.Close()

		if tree.RootNode().HasError() {
			parseErrors = true
			po.warnf(warnParseFailed, "%s (parse errors, best-effort extraction)", rel)
		}

		if err := safeExtract(ex, tree, source, rel, collected); err != nil {
			po.warnf(warnParseFailed, "%s (%v)", rel, err)
			return nil
		}
	}

	sort.SliceStable(collected.symbols, func(i, j int) bool {
		return len(collected.symbols[i].Qualified) < len(collected.symbols[j].Qualified)
	})

	return &fileResult{
		Rel:               rel,
		Language:          ex.Language(),
		Source:            source,
		Hash:              newHash,
		Symbols:           collected.symbols,
		Edges:             collected.edges,
		DispatchNames:     collected.dispatchNames,
		MentionedNames:    collected.mentionedNames,
		CgoExports:        collected.cgoExports,
		RustExports:       collected.rustExports,
		RustTestSymbols:   collected.rustTestSymbols,
		RustTraitMethods:  collected.rustTraitMethods,
		RustAllowDead:     collected.rustAllowDead,
		TSDecorated:       collected.tsDecorated,
		TSDefaultExports:  collected.tsDefaultExports,
		PyDecorated:       collected.pyDecorated,
		PyRoutes:          collected.pyRoutes,
		PyDjango:          collected.pyDjango,
		PyAllExports:      collected.pyAllExports,
		LangspecAnnotated: collected.lsAnnotated,
		SwiftRuntime:      collected.swiftRuntime,
		SwiftOpenTypes:    collected.swiftOpenTypes,
		SwiftSignatures:   collected.swiftSignatures,
		ParseErrors:       parseErrors,
	}
}

// unindexed adds to the result of a file the scan leaves out the names it
// mentions, for a language that can list them. An oversize file with none is
// reported as no result, as a file that could not be read is.
func unindexed(ex extract.Extractor, path string, fr *fileResult) *fileResult {
	if tm, ok := ex.(extract.TextMentioner); ok {
		if source, err := os.ReadFile(path); err == nil {
			fr.Language, fr.MentionedNames = ex.Language(), tm.MentionsInText(source)
		}
	}
	if fr.Oversize && len(fr.MentionedNames) == 0 {
		return nil
	}
	return fr
}

// skipForSize reports whether the file must be skipped for the size cap
// (or a failed stat), warning as it goes. Known edge: a previously-indexed
// generated file that has since grown past the cap is skipped here before
// the generated check ever sees it, so its stale rows survive until the
// file shrinks or is deleted. Accepted — not worth a capped header read.
func skipForSize(po parseOpts, path, rel string) bool {
	if po.maxFileSizeKB <= 0 {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		po.warnf(warnMetaError, "%s (%v)", rel, err)
		return true
	}
	if info.Size() > int64(po.maxFileSizeKB)*1024 {
		po.warnf(warnFileTooLarge, "%s (%d KB > %d KB max)", rel, info.Size()/1024, po.maxFileSizeKB)
		return true
	}
	return false
}

// standaloneOpts are the parse options of a goroutine-safe parse: every call
// gets a parser of its own, so nothing is shared.
func standaloneOpts(ctx context.Context, rel string, maxFileSizeKB int, warnf func(warningKind, string, ...any)) parseOpts {
	return parseOpts{
		ctx:           ctx,
		maxFileSizeKB: maxFileSizeKB,
		warnf:         warnf,
		parserFor: func(ex extract.Extractor) (*sitter.Parser, bool) {
			p := sitter.NewParser()
			if err := p.SetLanguage(ex.Grammar()); err != nil {
				p.Close()
				warnf(warnParseFailed, "%s (%v)", rel, err)
				return nil, false
			}
			return p, true // caller owns — parseFileCore will defer Close
		},
	}
}

// parseFileStandalone parses one file of a full scan.
func parseFileStandalone(
	ctx context.Context,
	path, rel string,
	hashMap map[string]sqlite.CachedFile,
	maxFileSizeKB int,
	wc *warningCollector,
	prog *progress,
) *fileResult {
	po := standaloneOpts(ctx, rel, maxFileSizeKB, func(kind warningKind, format string, args ...any) {
		wc.add(kind, fmt.Sprintf(format, args...))
		prog.incWarnings()
	})
	return parseFileCore(po, path, rel, func(hash string) bool {
		cached, ok := hashMap[rel]
		return ok && cached.Hash == hash
	})
}

// updateResult is what a live update read of one file. file is nil when there
// is nothing to write.
type updateResult struct {
	rel  string
	file *fileResult
	// unchanged says that the index holds this version already, unread that the
	// file could not be read.
	unchanged, unread bool
}

// parseUpdate parses the files of a live update in parallel, in the order given.
func (h *harness) parseUpdate(root string, rels []string, known map[string]sqlite.CachedFile) ([]updateResult, error) {
	results := make([]updateResult, len(rels))
	var g errgroup.Group
	g.SetLimit(runtime.NumCPU())
	for i, rel := range rels {
		g.Go(func() error {
			r := &results[i]
			r.rel = rel
			po := standaloneOpts(h.ctx, rel, h.maxFileSizeKB, func(kind warningKind, format string, args ...any) {
				h.addWarning(kind, format, args...)
				r.unread = r.unread || kind == warnMetaError
			})
			r.file = parseFileCore(po, filepath.Join(root, rel), rel, func(hash string) bool {
				cached, ok := known[rel]
				r.unchanged = ok && cached.Hash == hash
				return r.unchanged
			})
			return nil
		})
	}
	_ = g.Wait() // a file's own failure is a warning
	return results, h.ctx.Err()
}

// safeExtract wraps ex.Extract in a recover() so a bad extractor
// panicking on a weird CST node fails just this file, not the scan.
// Same posture as the fixture harness.
func safeExtract(ex extract.Extractor, tree *sitter.Tree, source []byte, rel string, c *collector) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("extractor panicked: %v", r)
		}
	}()
	return ex.Extract(tree, source, rel, c)
}

func safeExtractRaw(ex extract.RawExtractor, source []byte, rel string, c *collector) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("extractor panicked: %v", r)
		}
	}()
	return ex.ExtractRaw(source, rel, c)
}
