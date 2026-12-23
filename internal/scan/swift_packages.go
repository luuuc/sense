package scan

import (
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

// swiftBasesMetaKey holds what each Swift file writes as the bases of a type,
// `class Screen: UIViewController`, `extension UserDefaults: Storing`. The
// inherits edges cannot stand in for it: one with an end outside the repo is
// not recorded.
const swiftBasesMetaKey = "swift_bases"

// swiftSignaturesMetaKey holds the functions the extensions of each Swift file
// declare, with their labels (resolve/swift.go).
const swiftSignaturesMetaKey = "swift_signatures"

// swiftFacts is what the resolver needs of every Swift file, read by this scan
// or not.
type swiftFacts struct {
	// unread is the bases written in the files this scan did not read, as the
	// inherits edges a fresh scan would have pending.
	unread []pendingEdge
	// signatures is the functions every extension declares.
	signatures map[string]struct{}
}

type swiftBase struct {
	Type string `json:"t"`
	Base string `json:"b"`
}

// syncSwiftFacts records what the Swift files of this scan write, and returns
// it with what is stored of the others, so that a rescan of one file binds as
// a fresh scan would.
func (h *harness) syncSwiftFacts() swiftFacts {
	if !h.hasSwift() {
		return swiftFacts{}
	}
	files := h.filePaths("swift")
	if len(files) == 0 {
		return swiftFacts{}
	}
	signatures := map[string]struct{}{}
	for _, declared := range syncFileTable(h, swiftSignaturesMetaKey, files, h.swiftSignatures) {
		for _, s := range declared {
			signatures[s] = struct{}{}
		}
	}
	return swiftFacts{unread: h.syncSwiftBases(files), signatures: signatures}
}

// syncSwiftBases records the bases the files of this scan write and returns
// those of the others. A bare call is looked up on the types its own type
// inherits from, so the resolver has to know the whole chain.
func (h *harness) syncSwiftBases(files map[string]int64) []pendingEdge {
	read := map[int64]string{}
	var swiftFile int64 // any file the resolver knows is Swift
	for _, f := range h.indexedFiles {
		read[f.ID] = f.Path
		if f.Language == "swift" {
			swiftFile = f.ID
		}
	}
	rows := map[string][]swiftBase{}
	for i := range h.pendingEdges {
		pe := &h.pendingEdges[i]
		p := read[pe.FileID]
		if _, swift := files[p]; swift && pe.Kind == model.EdgeInherits {
			rows[p] = append(rows[p], swiftBase{Type: pe.SourceQualified, Base: pe.TargetName})
		}
	}
	var unread []pendingEdge
	for p, stored := range syncFileTable(h, swiftBasesMetaKey, files, rows) {
		if _, now := rows[p]; now {
			continue // its pending edges say so already (buildAncestry)
		}
		for _, b := range stored {
			unread = append(unread, pendingEdge{FileID: swiftFile, SourceQualified: b.Type, TargetName: b.Base, Kind: model.EdgeInherits})
		}
	}
	return unread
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
