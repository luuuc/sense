package sqlite

import (
	"errors"

	driver "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// IsBusy reports whether err means another process holds the database lock.
func IsBusy(err error) bool {
	return primaryCode(err) == sqlite3.SQLITE_BUSY
}

// IsReadOnly reports whether err means the database, or the directory SQLite
// needs for its side files, cannot be written.
func IsReadOnly(err error) bool {
	return primaryCode(err) == sqlite3.SQLITE_READONLY
}

// IsDamaged reports whether err means the file's content is unusable: not a
// database, malformed, or holding tables the schema cannot be applied to
// (SQLITE_ERROR). Rebuilding the index is the cure for all three.
func IsDamaged(err error) bool {
	switch primaryCode(err) {
	case sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB, sqlite3.SQLITE_ERROR:
		return true
	}
	return false
}

// primaryCode returns err's SQLite result code without the extended detail in
// the upper bits, or SQLITE_OK when err did not come from SQLite.
func primaryCode(err error) int {
	var e *driver.Error
	if !errors.As(err, &e) {
		return sqlite3.SQLITE_OK
	}
	return e.Code() & 0xff
}
