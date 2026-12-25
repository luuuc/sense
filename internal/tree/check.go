package tree

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

const (
	root       = "."
	ignoreFile = ".gitignore"
)

// rootRules are the files, besides every .gitignore, that say what to ignore.
var rootRules = []string{".senseignore", ".sense/config.yml"}

// Matcher tells which paths to leave out.
type Matcher interface {
	Match(rel string, isDir bool) bool
}

// Options say which files count.
type Options struct {
	// Key names everything else that decides which files count, such as the
	// languages. A state saved under another key is not used.
	Key string
	// Source reports whether a file of this name is a source file.
	Source func(rel string) bool
	// Matcher returns what to leave out. changed says that an ignore file may
	// differ since the last call.
	Matcher func(changed bool) (Matcher, error)
}

// Diff is what changed in a tree.
type Diff struct {
	// State is what the tree looks like now.
	State *State
	// Changed are the files that are new or may hold something else, Removed
	// those that are gone or no longer count.
	Changed, Removed []string
	// Full says that there was no state to compare with, so that Changed lists
	// every file and Removed none.
	Full bool
}

// Check compares the tree at dir with old, and returns nil when nothing
// changed. Without a usable old state, every file is new.
//
// Every date is read before the listing or the file it stands for, so a change
// that lands meanwhile shows up at the next check.
func Check(dir string, old *State, opts Options) (*Diff, error) {
	c := &check{dir: dir, opts: opts, start: time.Now()}
	if old == nil || old.key != opts.Key {
		return c.full(&State{})
	}
	now, err := c.sweep(old)
	if err != nil || !now.differs(old) {
		return nil, err
	}
	if differ(old.rules, now.rules) {
		return c.full(old)
	}
	diff, err := c.partial(old, now)
	if errors.Is(err, errNewRules) {
		return c.full(old)
	}
	return diff, err
}

type check struct {
	dir     string
	opts    Options
	start   time.Time
	matcher Matcher
	out     State
	// known holds the signature of the files already seen.
	known   map[string]signature
	changed []string
}

// statuses is what a sweep read, in the order of the state's lists.
type statuses struct{ dirs, files, rules []status }

func (c *check) sweep(old *State) (*statuses, error) {
	all, err := sweep(c.dir, slices.Concat(old.dirs, old.files), lstat)
	if err != nil {
		return nil, err
	}
	rules, err := sweep(c.dir, old.rules, stat)
	if err != nil {
		return nil, err
	}
	// The root may be a link. Losing it whole is a fault, not a deletion.
	if all[0], err = c.root(); err != nil {
		return nil, err
	}
	n := len(old.dirs)
	return &statuses{all[:n], all[n:], rules}, nil
}

func (c *check) root() (status, error) {
	st, err := stat(c.dir)
	if err == nil && st.kind != folder {
		err = fmt.Errorf("%s is not a folder", c.dir)
	}
	return st, err
}

func (s *statuses) differs(old *State) bool {
	return differ(old.dirs, s.dirs) || differ(old.files, s.files) || differ(old.rules, s.rules)
}

func differ(old []entry, now []status) bool {
	for i, e := range old {
		if e.sig != now[i].sig {
			return true
		}
	}
	return false
}

// full lists the whole tree under rules read again.
func (c *check) full(old *State) (*Diff, error) {
	var err error
	if c.matcher, err = c.opts.Matcher(true); err != nil {
		return nil, err
	}
	c.out, c.changed = State{key: c.opts.Key}, nil
	c.known = make(map[string]signature, len(old.files))
	for _, f := range old.files {
		c.known[f.rel] = f.sig
	}
	for _, rel := range rootRules {
		if err := c.addRule(rel); err != nil {
			return nil, err
		}
	}
	st, err := c.root()
	if err != nil {
		return nil, err
	}
	if err := c.list(root, st, c.addRule); err != nil {
		return nil, err
	}
	found := make(map[string]bool, len(c.out.files))
	for _, f := range c.out.files {
		found[f.rel] = true
	}
	var removed []string
	for _, f := range old.files {
		if !found[f.rel] {
			removed = append(removed, f.rel)
		}
	}
	return &Diff{State: &c.out, Changed: c.changed, Removed: removed, Full: len(old.dirs) == 0}, nil
}

func (c *check) addRule(rel string) error {
	st, err := stat(join(c.dir, rel))
	if err == nil {
		c.out.rules = append(c.out.rules, entry{rel, st.settled(c.start)})
	}
	return err
}

// list adds the folder at rel and everything under it. onRule is told of each
// .gitignore.
func (c *check) list(rel string, st status, onRule func(rel string) error) error {
	c.out.dirs = append(c.out.dirs, entry{rel, st.settled(c.start)})
	children, err := c.children(rel)
	if err != nil {
		return err
	}
	if _, ok := children[ignoreFile]; ok {
		if err := onRule(path.Join(rel, ignoreFile)); err != nil {
			return err
		}
	}
	for _, child := range slices.Sorted(maps.Keys(children)) {
		if err := c.add(path.Join(rel, child), children[child], onRule); err != nil {
			return err
		}
	}
	return nil
}

// children returns the names in a folder, and which are folders themselves. One
// that cannot be opened has none.
func (c *check) children(rel string) (map[string]bool, error) {
	entries, err := os.ReadDir(join(c.dir, rel))
	if err != nil && !unreachable(err) {
		return nil, err
	}
	names := make(map[string]bool, len(entries))
	for _, e := range entries {
		names[e.Name()] = e.IsDir()
	}
	return names, nil
}

// add adds what is at rel, if it counts.
func (c *check) add(rel string, isDir bool, onRule func(rel string) error) error {
	if !isDir && !c.opts.Source(rel) {
		return nil // most of what a tree holds: not worth reading
	}
	st, err := lstat(join(c.dir, rel))
	if err != nil {
		return err
	}
	if st.kind == folder && !strings.HasPrefix(path.Base(rel), ".") && !c.matcher.Match(rel, true) {
		return c.list(rel, st, onRule)
	}
	if st.kind == regular && c.opts.Source(rel) && !c.matcher.Match(rel, false) {
		c.addFile(rel, st)
	}
	return nil
}

func (c *check) addFile(rel string, st status) {
	if was, ok := c.known[rel]; !ok || was != st.sig {
		c.changed = append(c.changed, rel)
		st.sig = st.settled(c.start)
	}
	c.out.files = append(c.out.files, entry{rel, st.sig})
}

// errNewRules says that a .gitignore appeared, so any folder may count or not.
var errNewRules = errors.New("tree: new ignore file")

// partial lists only the folders that changed.
func (c *check) partial(old *State, now *statuses) (*Diff, error) {
	var err error
	if c.matcher, err = c.opts.Matcher(false); err != nil {
		return nil, err
	}
	c.out = State{key: old.key, rules: old.rules}
	c.known = map[string]signature{}
	p := &partial{check: c, listed: map[string]map[string]bool{}, alive: map[string]bool{}, dirs: map[string]bool{}}
	for _, d := range old.dirs {
		p.dirs[d.rel] = true
	}
	for i, d := range old.dirs {
		if err := p.keepDir(d, now.dirs[i]); err != nil {
			return nil, err
		}
	}
	var removed []string
	for i, f := range old.files {
		if now.files[i].kind == regular && p.has(f.rel) {
			c.known[f.rel] = f.sig
			c.addFile(f.rel, now.files[i])
		} else {
			removed = append(removed, f.rel)
		}
	}
	if err := p.addNew(); err != nil {
		return nil, err
	}
	return &Diff{State: &c.out, Changed: c.changed, Removed: removed}, nil
}

// partial is a check that keeps the folders whose date did not move.
type partial struct {
	*check
	// listed holds the names in each folder that changed.
	listed map[string]map[string]bool
	// alive are the known folders still there, dirs all the known ones.
	alive, dirs map[string]bool
}

// has reports whether the parent folder of rel still holds it. The name counts,
// not only the file: on a disk that ignores case, Foo answers to foo.
func (p *partial) has(rel string) bool {
	parent := path.Dir(rel)
	names, listed := p.listed[parent]
	_, named := names[path.Base(rel)]
	return p.alive[parent] && (named || !listed)
}

// keepDir keeps a known folder that is still there, and lists it if it changed.
func (p *partial) keepDir(d entry, st status) error {
	if d.rel != root && (st.kind != folder || !p.has(d.rel)) {
		return nil
	}
	p.alive[d.rel] = true
	if st.sig == d.sig {
		p.out.dirs = append(p.out.dirs, d)
		return nil
	}
	p.out.dirs = append(p.out.dirs, entry{d.rel, st.settled(p.start)})
	names, err := p.children(d.rel)
	if err != nil {
		return err
	}
	p.listed[d.rel] = names
	gitignore := path.Join(d.rel, ignoreFile)
	if _, ok := names[ignoreFile]; ok && !slices.ContainsFunc(p.out.rules, func(r entry) bool { return r.rel == gitignore }) {
		return errNewRules
	}
	return nil
}

// addNew adds what the changed folders hold that was not known.
func (p *partial) addNew() error {
	for _, dir := range slices.Clone(p.out.dirs) {
		names := p.listed[dir.rel]
		for _, name := range slices.Sorted(maps.Keys(names)) {
			rel := path.Join(dir.rel, name)
			if _, known := p.known[rel]; known || p.dirs[rel] && p.alive[rel] {
				continue
			}
			if err := p.add(rel, names[name], func(string) error { return errNewRules }); err != nil {
				return err
			}
		}
	}
	return nil
}
