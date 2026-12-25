// Package flock locks files between processes. The system drops a lock when its
// owner dies, so none is ever left behind.
package flock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// A waiting process tries again after firstRetry, then less and less often.
const (
	firstRetry = 5 * time.Millisecond
	lastRetry  = 50 * time.Millisecond
)

// Exclusive takes the lock at path for one holder, and waits for it until ctx
// ends. With a ctx that has ended it tries once.
func Exclusive(ctx context.Context, path string) (release func(), err error) {
	return take(ctx, path, syscall.LOCK_EX)
}

// Shared is Exclusive for a lock that others may share.
func Shared(ctx context.Context, path string) (release func(), err error) {
	return take(ctx, path, syscall.LOCK_SH)
}

func take(ctx context.Context, path string, how int) (release func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open lock: %w", err)
	}
	if err := wait(ctx, f, how); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("take lock %s: %w", path, err)
	}
	return func() { _ = f.Close() }, nil // closing drops the lock
}

func wait(ctx context.Context, f *os.File, how int) error {
	for retry := firstRetry; ; retry = min(2*retry, lastRetry) {
		err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(retry):
		}
	}
}
