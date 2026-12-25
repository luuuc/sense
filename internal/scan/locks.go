package scan

import "path/filepath"

// UpdateLock is the file that whoever changes the index locks while it does.
// Two at once could end with an older version of a file in the index and a tree
// state that calls it current. Whoever reads the index can share the lock, so as
// not to read an update that is half done.
func UpdateLock(senseDir string) string { return filepath.Join(senseDir, "update.lock") }

// EmbedLock is the file that a process locks while it embeds. The others wait,
// then find the work done.
func EmbedLock(senseDir string) string { return filepath.Join(senseDir, "embed.lock") }
