// Package tree remembers what a working tree looked like and tells what
// changed in it since. It only reads dates, sizes and inodes, and lists the
// folders that changed. What the files hold is the caller's subject.
package tree

import (
	"encoding/binary"
	"errors"
)

// State is what a tree looked like at one check.
type State struct {
	// key names the rules the tree was read under; see Options.Key.
	key string
	// dirs lists every folder that counts, each one after its parent.
	dirs []entry
	// files are the source files in them.
	files []entry
	// rules are the files that say what to ignore. Those that would count
	// anywhere are listed even when absent.
	rules []entry
}

type entry struct {
	rel string
	sig signature
}

// Files returns the path of every source file.
func (s *State) Files() []string {
	out := make([]string, len(s.files))
	for i, f := range s.files {
		out[i] = f.rel
	}
	return out
}

// Doubt makes the next check report the given files as changed again.
func (s *State) Doubt(rels []string) {
	doubted := make(map[string]bool, len(rels))
	for _, rel := range rels {
		doubted[rel] = true
	}
	for i := range s.files {
		if doubted[s.files[i].rel] {
			s.files[i].sig = unsure
		}
	}
}

// Encode returns the state as bytes, for Decode.
func (s *State) Encode() []byte {
	b := binary.AppendUvarint(nil, uint64(len(s.key)))
	b = append(b, s.key...)
	for _, list := range [][]entry{s.dirs, s.files, s.rules} {
		b = binary.AppendUvarint(b, uint64(len(list)))
		for _, e := range list {
			b = binary.AppendUvarint(b, uint64(len(e.rel)))
			b = append(b, e.rel...)
			b = binary.LittleEndian.AppendUint64(b, uint64(e.sig))
		}
	}
	return b
}

var errDamaged = errors.New("tree: damaged state")

// Decode reads what Encode wrote.
func Decode(b []byte) (*State, error) {
	d := decoder{bytes: b, text: string(b)}
	s := &State{key: d.string()}
	for _, list := range []*[]entry{&s.dirs, &s.files, &s.rules} {
		*list = d.entries()
	}
	if d.damaged || d.at != len(b) || len(s.dirs) == 0 {
		return nil, errDamaged
	}
	return s, nil
}

// decoder reads bytes from at. text is the same bytes, so that every path is a
// slice of one string.
type decoder struct {
	bytes   []byte
	text    string
	at      int
	damaged bool
}

func (d *decoder) length() int {
	n, size := binary.Uvarint(d.bytes[d.at:])
	if size <= 0 || n > uint64(len(d.bytes)-d.at-size) { //nolint:gosec // not negative: Uvarint read size bytes from there
		d.damaged = true
		return 0
	}
	d.at += size
	return int(n) //nolint:gosec // no more than what is left to read
}

func (d *decoder) string() string {
	n := d.length()
	d.at += n
	return d.text[d.at-n : d.at]
}

func (d *decoder) entries() []entry {
	n := d.length()
	list := make([]entry, 0, n)
	for range n {
		rel := d.string()
		if d.damaged || len(d.bytes)-d.at < 8 {
			d.damaged = true
			return nil
		}
		list = append(list, entry{rel, signature(binary.LittleEndian.Uint64(d.bytes[d.at:]))})
		d.at += 8
	}
	return list
}
