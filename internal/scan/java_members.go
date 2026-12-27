package scan

import (
	"slices"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/resolve"
)

// java_members.go keeps the type of every Java member other files reach, so
// that the resolver can type a call through one (resolve/java.go). A scan of
// the calling file alone does not read the classes on the way: they are stored
// per file (file_table.go), with the type as written.

const javaMembersMetaKey = "java_members"

// syncJavaMembers records the members of the files this scan read, and returns
// them with what is stored of the others, by class. An update that reads no
// Java needs them too: it can link untouched Java files again.
func (h *harness) syncJavaMembers() map[resolve.JavaClass]map[string]extract.JavaMember {
	files := h.filePaths("java")
	if len(files) == 0 {
		return nil
	}
	out := map[resolve.JavaClass]map[string]extract.JavaMember{}
	for path, members := range syncFileTable(h, javaMembersMetaKey, files, h.javaMembers) {
		for _, m := range members {
			class := resolve.JavaClass{Name: m.Class, FileID: files[path]}
			if out[class] == nil {
				out[class] = map[string]extract.JavaMember{}
			}
			out[class][m.Name] = m
		}
	}
	return out
}

// addChangedJavaMembers adds the members of the changed files whose type is
// another than before. A call goes through them by name, from files that may
// not name the class.
func (h *harness) addChangedJavaMembers(c *changedSet, changed []*fileResult, gone []string) {
	h.javaMembersBefore, _ = readFileTable[extract.JavaMember](h, javaMembersMetaKey)
	mark := func(old, now []extract.JavaMember) {
		for _, m := range old {
			if !slices.Contains(now, m) {
				c.types[m.Class] = true
				c.names.add(m.Name)
			}
		}
	}
	for _, fr := range changed {
		before := h.javaMembersBefore[fr.Rel]
		mark(before, fr.JavaMembers)
		mark(fr.JavaMembers, before)
	}
	for _, rel := range gone {
		mark(h.javaMembersBefore[rel], nil)
	}
}

// addJavaMembersOf adds the members that give one of the changed types. A chain
// that goes on from the type passes through one of them, and may name nothing
// else of what changed.
func (h *harness) addJavaMembersOf(c *changedSet) {
	names := map[string]bool{}
	for t := range c.types {
		names[lastWord(t)] = true
	}
	for _, byPath := range []map[string][]extract.JavaMember{h.javaMembersBefore, h.javaMembers} {
		for _, members := range byPath {
			for _, m := range members {
				if names[lastWord(m.Type)] {
					c.names.add(m.Name)
				}
			}
		}
	}
}
