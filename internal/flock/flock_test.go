package flock_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/flock"
)

func TestLocksWaitForEachOther(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	over, cancel := context.WithCancel(context.Background())
	cancel() // try once
	type take = func(context.Context, string) (func(), error)
	for _, tc := range []struct {
		name          string
		first, second take
		free          bool
	}{
		{"exclusive then exclusive", flock.Exclusive, flock.Exclusive, false},
		{"exclusive then shared", flock.Exclusive, flock.Shared, false},
		{"shared then exclusive", flock.Shared, flock.Exclusive, false},
		{"shared then shared", flock.Shared, flock.Shared, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release, err := tc.first(over, path)
			if err != nil {
				t.Fatal(err)
			}
			second, err := tc.second(over, path)
			if tc.free {
				if err != nil {
					t.Fatal(err)
				}
				second()
			} else if !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want that the wait ended", err)
			}
			time.AfterFunc(30*time.Millisecond, release)
			second, err = tc.second(context.Background(), path)
			if err != nil {
				t.Fatalf("after the release: %v", err)
			}
			second()
		})
	}
}

func TestNoLockWithoutItsFolder(t *testing.T) {
	if _, err := flock.Exclusive(context.Background(), filepath.Join(t.TempDir(), "gone", "lock")); err == nil {
		t.Error("expected an error")
	}
}
