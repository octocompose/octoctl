// Package lock takes advisory filesystem locks that the kernel releases when the holding process exits.
//
// Locks are per process: acquiring a path this process already holds returns
// another handle on the same file lock instead of waiting on itself, which is
// what nesting needs (an upgrade holds a target's build lock and renders that
// same target's live build from inside it). The other side of that rule is that
// a process must not run two writers on one path at once.
package lock

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gofrs/flock"
)

// retry is the interval between attempts while another process holds the lock.
const retry = 100 * time.Millisecond

// DefaultWait bounds a lock wait in code that has no command context to inherit.
const DefaultWait = 5 * time.Second

// ErrSharedHeld reports a writer that this process already has as a reader.
var ErrSharedHeld = errors.New("path is held shared by this process")

var (
	mu   sync.Mutex
	held = map[string]*entry{}
)

type entry struct {
	file   *flock.Flock
	shared bool
	refs   int
}

// Lock is one held lock on one path.
type Lock struct {
	path     string
	released bool
}

// Path returns the path of the file the lock is held on.
func (l *Lock) Path() string {
	return l.path
}

// Release drops one handle; the file lock itself is dropped with the last one.
func (l *Lock) Release() error {
	mu.Lock()

	if l.released {
		mu.Unlock()
		return nil
	}
	l.released = true

	e, ok := held[l.path]
	if !ok {
		mu.Unlock()
		return nil
	}

	e.refs--
	if e.refs > 0 {
		mu.Unlock()
		return nil
	}

	delete(held, l.path)
	mu.Unlock()

	err := e.file.Unlock()
	if err != nil {
		return fmt.Errorf("releasing %s: %w", l.path, err)
	}

	err = e.file.Close()
	if err != nil {
		return fmt.Errorf("closing %s: %w", l.path, err)
	}

	return nil
}

// Exclusive waits for the only holder of path.
func Exclusive(ctx context.Context, path string) (*Lock, error) {
	return acquire(ctx, path, false)
}

// Shared waits for a reader slot on path: readers share it, a writer excludes it.
func Shared(ctx context.Context, path string) (*Lock, error) {
	return acquire(ctx, path, true)
}

// Wait is Exclusive over a DefaultWait deadline, for callers with no context of their own.
func Wait(path string) (*Lock, error) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultWait)
	defer cancel()

	return Exclusive(ctx, path)
}

func acquire(ctx context.Context, path string, shared bool) (*Lock, error) {
	for {
		mu.Lock()
		e, ok := held[path]
		if ok {
			if !shared && e.shared {
				mu.Unlock()
				return nil, fmt.Errorf("%w: %s", ErrSharedHeld, path)
			}
			e.refs++
			mu.Unlock()

			return &Lock{path: path}, nil
		}
		mu.Unlock()

		file := flock.New(path)

		err := try(ctx, file, shared)
		if err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("waiting for %s: %w (another octoctl run holds it)", path, err)
		}

		mu.Lock()
		if _, ok := held[path]; ok {
			// Another goroutine took it first; the map is the authority.
			mu.Unlock()
			_ = file.Unlock()
			_ = file.Close()

			continue
		}
		held[path] = &entry{file: file, shared: shared, refs: 1}
		mu.Unlock()

		return &Lock{path: path}, nil
	}
}

func try(ctx context.Context, file *flock.Flock, shared bool) error {
	var (
		ok  bool
		err error
	)
	if shared {
		ok, err = file.TryRLockContext(ctx, retry)
	} else {
		ok, err = file.TryLockContext(ctx, retry)
	}
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("not acquired")
	}

	return nil
}
