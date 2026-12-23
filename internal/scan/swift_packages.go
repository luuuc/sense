package scan

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

// swiftFiles lists the Swift files this scan read, with what each imports.
func (h *harness) swiftFiles() map[int64]resolve.SwiftFile {
	files := map[int64]resolve.SwiftFile{}
	for _, f := range h.indexedFiles {
		if f.Language == "swift" {
			files[f.ID] = resolve.SwiftFile{Path: filepath.ToSlash(f.Path), Imports: map[string]bool{}}
		}
	}
	for i := range h.pendingEdges {
		pe := &h.pendingEdges[i]
		if f, ok := files[pe.FileID]; ok && pe.Kind == model.EdgeImports {
			// `import struct Models.Order` still opens module Models here.
			module, _, _ := strings.Cut(pe.TargetName, ".")
			f.Imports[module] = true
		}
	}
	return files
}

// hasSwift reports whether this scan read any Swift file.
func (h *harness) hasSwift() bool {
	return slices.ContainsFunc(h.indexedFiles, func(f indexedFile) bool { return f.Language == "swift" })
}

// addSwiftFacts gives the resolver what it needs of the Swift files this scan
// did not read: the bases of their types and the functions their extensions
// declare.
func (h *harness) addSwiftFacts(resolver *resolve.Index, refs []model.SymbolRef) error {
	if !h.hasSwift() {
		return nil
	}
	bases, err := h.persistedSwiftBases(refs)
	if err != nil {
		return err
	}
	resolver.WithSwiftBases(bases)
	signatures, err := readNameSet(h.ctx, h.idx, swiftSignaturesMetaKey)
	if err != nil {
		return fmt.Errorf("load the Swift signatures: %w", err)
	}
	resolver.WithSwiftSignatures(signatures)
	return nil
}

// persistedSwiftBases maps each Swift type to its bases, from the inherits
// edges of files this scan did not read. A bare call is looked up on the
// types its own type inherits from, so a rescan of one file has to know the
// whole chain a fresh scan would.
func (h *harness) persistedSwiftBases(refs []model.SymbolRef) (map[string][]string, error) {
	edges, err := h.idx.EdgesOfKind(h.ctx, model.EdgeInherits)
	if err != nil {
		return nil, fmt.Errorf("load inherits edges for the Swift bases: %w", err)
	}
	changed := make(map[int64]bool, len(h.changedFileIDs))
	for _, id := range h.changedFileIDs {
		changed[id] = true
	}
	swift := map[int64]string{}
	for _, r := range refs {
		if r.Language == "swift" {
			swift[r.ID] = r.Qualified
		}
	}
	bases := map[string][]string{}
	for _, e := range edges {
		if e.SourceID == nil || changed[e.FileID] {
			continue
		}
		if typ, base := swift[*e.SourceID], swift[e.TargetID]; typ != "" && base != "" {
			bases[typ] = append(bases[typ], base)
		}
	}
	return bases, nil
}

// collectSwiftPackages reads every Package.swift for the Swift module lane
// (resolve/swift_modules.go).
func (h *harness) collectSwiftPackages() []resolve.SwiftPackage {
	var pkgs []resolve.SwiftPackage
	for _, rel := range h.walkConfigFiles(func(name string) bool { return name == "Package.swift" }) {
		data, err := os.ReadFile(filepath.Join(h.root, rel))
		if err != nil {
			continue
		}
		pkgs = append(pkgs, resolve.SwiftPackage{
			Dir:     filepath.ToSlash(filepath.Dir(rel)),
			Targets: swiftTargetPaths(string(data)),
		})
	}
	return pkgs
}

var (
	swiftTargetCall = regexp.MustCompile(`\.\w*[tT]arget\(`)
	swiftNameArg    = regexp.MustCompile(`\bname:\s*"([^"]+)"`)
	swiftPathArg    = regexp.MustCompile(`\bpath:\s*"([^"]+)"`)
)

// swiftTargetPaths returns the targets a manifest places with `path:`, by
// directory. A target without one sits in Sources/<name> or Tests/<name>.
func swiftTargetPaths(manifest string) map[string]string {
	targets := map[string]string{}
	for _, at := range swiftTargetCall.FindAllStringIndex(manifest, -1) {
		args := ownArguments(manifest[at[1]:])
		name, dir := swiftNameArg.FindStringSubmatch(args), swiftPathArg.FindStringSubmatch(args)
		if name != nil && dir != nil {
			targets[path.Clean(dir[1])] = name[1]
		}
	}
	return targets
}

// ownArguments returns the arguments of a call whose opening parenthesis was
// just read, without those of the calls nested in it: a target's dependency
// list names other targets.
func ownArguments(s string) string {
	var own strings.Builder
	depth := 1
	for _, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 {
			break
		}
		if depth == 1 {
			own.WriteRune(r)
		}
	}
	return own.String()
}
