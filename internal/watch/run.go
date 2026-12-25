// Package watch is `sense scan --watch`: a scan, then a check of the files every
// few seconds until it is stopped.
package watch

import (
	"context"
	"fmt"
	"io"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/luuuc/sense/internal/freshen"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/sqlite"
)

const (
	// pause is the time between two checks.
	pause = 2 * time.Second
	// restFactor is how many times longer than a check the pause after it lasts,
	// up to longestPause, so that a large repo does not keep a core busy.
	restFactor   = 20
	longestPause = 10 * time.Second
)

// Run scans the project at root, then keeps its index up to date until ctx ends
// or the process is told to stop. It reports to out.
func Run(ctx context.Context, root string, embeddings bool, out io.Writer) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log := func(format string, args ...any) {
		_, _ = fmt.Fprintf(out, time.Now().UTC().Format("15:04:05")+" sense: "+format+"\n", args...)
	}

	if _, err := scan.Run(ctx, scan.Options{Root: root, Output: out, Warnings: out, EmbeddingsEnabled: embeddings}); err != nil {
		return fmt.Errorf("initial scan: %w", err)
	}
	idx, vectors, end, err := begin(ctx, root)
	if err != nil {
		return err
	}
	defer end()

	changes := make(chan struct{}, 1)
	if embeddings {
		done := make(chan struct{})
		go func() {
			defer close(done)
			embedAfter(ctx, changes, func() (int, error) { return scan.EmbedPending(ctx, vectors, root) }, log)
		}()
		defer func() { <-done }()
	}

	log("watching for changes")
	checkRepeatedly(ctx, freshen.NewChecker(root, idx).Check, changes, log)
	log("shutting down")
	return nil // ctx has ended, and with it the embedding
}

// begin marks the index as in use and opens it twice, for the updates and for
// the embeddings, which run at the same time. end undoes both.
func begin(ctx context.Context, root string) (idx, vectors *sqlite.Adapter, end func(), err error) {
	release, err := freshen.HoldSession(root)
	if err != nil {
		return nil, nil, nil, err
	}
	path := filepath.Join(root, ".sense", "index.db")
	idx, err = sqlite.Open(ctx, path)
	if err == nil {
		vectors, err = sqlite.Open(ctx, path)
	}
	end = func() {
		for _, a := range []*sqlite.Adapter{vectors, idx} {
			if a != nil {
				_ = a.Close()
			}
		}
		release()
	}
	if err != nil {
		end()
		return nil, nil, nil, fmt.Errorf("open the index: %w", err)
	}
	return idx, vectors, end, nil
}

// checkRepeatedly runs check until ctx ends, and tells changes when the index
// may have changed. A check that fails is tried again after the pause.
func checkRepeatedly(ctx context.Context, check func(context.Context) (bool, error), changes chan<- struct{}, log func(string, ...any)) {
	for ctx.Err() == nil {
		start := time.Now()
		changed, err := check(ctx)
		took := time.Since(start)
		rest := pause
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			log("index check failed: %v", err)
		case changed:
			log("index updated in %s", took.Round(time.Millisecond))
			select {
			case changes <- struct{}{}:
			default: // told already
			}
		default:
			rest = min(max(pause, restFactor*took), longestPause)
		}
		select {
		case <-ctx.Done():
		case <-time.After(rest):
		}
	}
}

// embedAfter embeds what the scan left, then what each change leaves, until ctx
// ends.
func embedAfter(ctx context.Context, changes <-chan struct{}, embed func() (int, error), log func(string, ...any)) {
	for {
		n, err := embed()
		if err != nil && ctx.Err() == nil {
			log("embedding failed: %v", err)
		}
		if n > 0 {
			log("%d symbols embedded", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-changes:
		}
	}
}
