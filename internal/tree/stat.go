package tree

import (
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"syscall"
	"time"
)

// signature sums up the dates, size and inode of a file or folder. It is 0 for
// what is not there.
type signature uint64

// unsure never matches, so the entry is read again at the next check.
const unsure signature = 1

type kind int

const (
	missing kind = iota
	regular
	folder
	other // a link, a socket, ...
)

type status struct {
	sig     signature
	kind    kind
	changed int64 // when the file system last changed it, in nanoseconds
}

// lstat reads one entry, and does not follow links. A path that cannot be
// reached is missing. Any other failure is an error: a disk that does not
// answer must not look like a deleted file.
func lstat(path string) (status, error) { return read(path, syscall.Lstat) }

// stat is lstat, but follows links.
func stat(path string) (status, error) { return read(path, syscall.Stat) }

func read(path string, call func(string, *syscall.Stat_t) error) (status, error) {
	var s syscall.Stat_t
	err := call(path, &s)
	for errors.Is(err, syscall.EINTR) {
		err = call(path, &s)
	}
	if unreachable(err) {
		return status{}, nil
	}
	if err != nil {
		return status{}, fmt.Errorf("read %s: %w", path, err)
	}
	modified, changed := times(&s)
	st := status{kind: other, changed: changed}
	switch s.Mode & syscall.S_IFMT {
	case syscall.S_IFREG:
		st.kind = regular
	case syscall.S_IFDIR:
		st.kind = folder
	}
	h := mix(mix(mix(mix(0, uint64(modified)), uint64(changed)), uint64(s.Size)), s.Ino) //nolint:gosec // only bits to hash
	st.sig = signature(h | 2)                                                            // neither 0 nor unsure
	return st, nil
}

func unreachable(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.ENOTDIR)
}

func mix(h, v uint64) uint64 {
	h = (h ^ v) * 0x9E3779B97F4A7C15
	return h ^ h>>29
}

// settleTime is how long after a change a signature is not trusted. A second
// change can fall in the same tick of the file system's clock, up to 2 s on
// some, and leaves the same signature. A variable only so that tests can turn it
// off.
var settleTime = 2 * time.Second

// settled returns the signature to remember of an entry read in a check that
// began at start.
func (s status) settled(start time.Time) signature {
	if s.changed > start.Add(-settleTime).UnixNano() && s.changed < time.Now().Add(settleTime).UnixNano() {
		return unsure
	}
	return s.sig
}

// join is filepath.Join for paths that are already clean.
func join(dir, rel string) string { return dir + "/" + rel }

// statWorkers is how many entries a sweep reads at once.
const statWorkers = 4

// sweep reads every entry, in order, with several workers.
func sweep(root string, entries []entry, read func(string) (status, error)) ([]status, error) {
	out := make([]status, len(entries))
	errs := make([]error, statWorkers)
	var wg sync.WaitGroup
	for w := range statWorkers {
		wg.Go(func() {
			// Each takes one stretch, as neighbours are quicker to read together.
			for i := w * len(entries) / statWorkers; i < (w+1)*len(entries)/statWorkers; i++ {
				if out[i], errs[w] = read(join(root, entries[i].rel)); errs[w] != nil {
					return
				}
			}
		})
	}
	wg.Wait()
	return out, errors.Join(errs...)
}
