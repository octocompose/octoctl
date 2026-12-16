// Package builds owns the rendered build directory layout and its crash contract.
package builds

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/octocompose/octoctl/internal/lock"
)

const (
	newSuffix    = ".new"
	oldSuffix    = ".old"
	failedSuffix = ".failed"
)

// Path returns the live build directory for target under cwd.
func Path(cwd string, target string) string {
	return filepath.Join(cwd, "builds", target)
}

// Lock waits for the target's build lock, which the kernel drops when the holder dies.
func Lock(ctx context.Context, cwd string, target string) (*lock.Lock, error) {
	path := Path(cwd, target) + ".lock"

	err := os.MkdirAll(filepath.Dir(path), 0o750)
	if err != nil {
		return nil, fmt.Errorf("creating builds dir for %s: %w", target, err)
	}

	return lock.Exclusive(ctx, path)
}

// Stage creates an empty staging directory for target and returns it.
func Stage(cwd string, target string) (string, error) {
	dir := Path(cwd, target) + newSuffix
	err := os.RemoveAll(dir)
	if err != nil {
		return "", fmt.Errorf("discarding staged build %s: %w", dir, err)
	}

	err = os.MkdirAll(dir, 0o750)
	if err != nil {
		return "", fmt.Errorf("creating staged build %s: %w", dir, err)
	}

	return dir, nil
}

// Swap moves the live build aside, promotes the staged build, and drops the old one.
func Swap(cwd string, target string) error {
	live := Path(cwd, target)
	staged := live + newSuffix
	old := live + oldSuffix

	_, err := os.Stat(live)
	if err == nil {
		err = os.Rename(live, old)
		if err != nil {
			return fmt.Errorf("moving live build %s aside: %w", live, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat live build %s: %w", live, err)
	}

	err = os.Rename(staged, live)
	if err != nil {
		return fmt.Errorf("promoting staged build %s: %w", staged, err)
	}

	err = os.RemoveAll(old)
	if err != nil {
		return fmt.Errorf("removing previous build %s: %w", old, err)
	}

	return nil
}

// Discard removes the staged build for target.
func Discard(cwd string, target string) error {
	staged := Path(cwd, target) + newSuffix

	err := os.RemoveAll(staged)
	if err != nil {
		return fmt.Errorf("discarding staged build %s: %w", staged, err)
	}

	return nil
}

// Fail moves the staged build aside as <target>.failed and returns its path.
func Fail(cwd string, target string) (string, error) {
	live := Path(cwd, target)
	staged := live + newSuffix
	failed := live + failedSuffix

	err := os.RemoveAll(failed)
	if err != nil {
		return "", fmt.Errorf("replacing kept build %s: %w", failed, err)
	}

	err = os.Rename(staged, failed)
	if err != nil {
		return "", fmt.Errorf("keeping staged build %s: %w", staged, err)
	}

	return failed, nil
}

// Recover repairs the transient state an interrupted swap leaves behind and
// makes sure the live dir exists; it never touches <target>.failed.
func Recover(cwd string, target string) error {
	live := Path(cwd, target)
	staged := live + newSuffix
	old := live + oldSuffix

	_, err := os.Stat(live)
	switch {
	case err == nil:
		err = os.RemoveAll(old)
		if err != nil {
			return fmt.Errorf("removing previous build %s: %w", old, err)
		}
	case errors.Is(err, os.ErrNotExist):
		_, err = os.Stat(old)
		if err == nil {
			err = os.Rename(old, live)
			if err != nil {
				return fmt.Errorf("restoring previous build %s: %w", old, err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("stat previous build %s: %w", old, err)
		}
	default:
		return fmt.Errorf("stat live build %s: %w", live, err)
	}

	err = os.RemoveAll(staged)
	if err != nil {
		return fmt.Errorf("discarding staged build %s: %w", staged, err)
	}

	err = os.MkdirAll(live, 0o750)
	if err != nil {
		return fmt.Errorf("creating live build %s: %w", live, err)
	}

	return nil
}
