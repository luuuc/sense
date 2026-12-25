package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The tree state is what the working tree looked like when the index last
// caught up with it. It lives in the index, so that a deleted or rebuilt index
// never comes with a state that calls it current. Its version changes at every
// save, which tells a process whether another one saved since.

// TreeStateVersion returns the version of the saved tree state, 0 without one.
func (a *Adapter) TreeStateVersion(ctx context.Context) (int64, error) {
	var version int64
	err := a.db.QueryRowContext(ctx, `SELECT version FROM sense_tree_state`).Scan(&version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("sqlite TreeStateVersion: %w", err)
	}
	return version, nil
}

// TreeState returns the saved tree state and its version, 0 without one.
func (a *Adapter) TreeState(ctx context.Context) (state []byte, version int64, err error) {
	err = a.db.QueryRowContext(ctx, `SELECT state, version FROM sense_tree_state`).Scan(&state, &version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, 0, fmt.Errorf("sqlite TreeState: %w", err)
	}
	return state, version, nil
}

// SaveTreeState replaces the tree state and returns its new version. Versions
// are dates, so one never comes back after a rebuild.
func (a *Adapter) SaveTreeState(ctx context.Context, state []byte) (int64, error) {
	var version int64
	err := a.db.QueryRowContext(ctx, `INSERT INTO sense_tree_state (id, version, state) VALUES (1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET version = MAX(excluded.version, version + 1), state = excluded.state
		RETURNING version`, time.Now().UnixNano(), state).Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("sqlite SaveTreeState: %w", err)
	}
	return version, nil
}

// HasUnfinishedFiles reports whether an update died before it wrote the links
// of all its files; see MarkUnlinked.
func (a *Adapter) HasUnfinishedFiles(ctx context.Context) (bool, error) {
	var found bool
	err := a.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sense_files WHERE hash = '')`).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("sqlite HasUnfinishedFiles: %w", err)
	}
	return found, nil
}
