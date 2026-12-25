package freshen

import (
	"context"
	"os"
	"path/filepath"

	"github.com/luuuc/sense/internal/flock"
)

func sessionLock(root string) string { return filepath.Join(root, ".sense", "session.lock") }

// HoldSession marks the index of the project at root as in use until release.
// Any number of sessions can hold it. The system drops the mark of one that dies.
func HoldSession(root string) (release func(), err error) {
	return flock.Shared(context.Background(), sessionLock(root))
}

// InSession reports whether a live process holds the index with HoldSession.
func InSession(root string) bool {
	path := sessionLock(root)
	if _, err := os.Stat(path); err != nil {
		return false // taking the lock would create the file
	}
	once, cancel := context.WithCancel(context.Background())
	cancel()
	release, err := flock.Exclusive(once, path)
	if err != nil {
		return true
	}
	release()
	return false
}
