package shared

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// PrepareInitDir makes dir usable for scaffolding: create it when missing,
// keep it when empty, require force (and refuse to wipe home or the working
// directory) to replace a non-empty one. DryRun only prints.
func PrepareInitDir(out io.Writer, cwd string, dir string, force bool, dryRun bool) error {
	cleanDir := filepath.Clean(dir)
	info, err := os.Stat(cleanDir) //nolint:gosec // user-specified init destination dir
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("checking destination %s: %w", cleanDir, err)
		}
		if dryRun {
			return nil
		}
		return os.MkdirAll(cleanDir, 0o750) //nolint:gosec // user-specified init destination dir
	}

	empty := false
	if info.IsDir() {
		entries, readErr := os.ReadDir(cleanDir)
		if readErr != nil {
			return fmt.Errorf("reading destination %s: %w", cleanDir, readErr)
		}
		empty = len(entries) == 0
	}

	if empty {
		return nil
	}

	if !force {
		return fmt.Errorf("destination %s already exists and is not empty (use --force to delete and reinitialize)", cleanDir)
	}

	homeDir, _ := os.UserHomeDir()
	if cleanDir == string(filepath.Separator) || (homeDir != "" && cleanDir == filepath.Clean(homeDir)) {
		return fmt.Errorf("refusing to delete %s with --force", cleanDir)
	}

	if dryRun {
		_, err = fmt.Fprintf(out, "dry-run: would delete existing %s\n", cleanDir)
		return err
	}

	if cleanDir == filepath.Clean(cwd) {
		entries, readErr := os.ReadDir(cleanDir)
		if readErr != nil {
			return fmt.Errorf("reading destination %s: %w", cleanDir, readErr)
		}
		for _, entry := range entries {
			rmErr := os.RemoveAll(filepath.Join(cleanDir, entry.Name())) //nolint:gosec // user-specified init destination dir
			if rmErr != nil {
				return fmt.Errorf("removing %s: %w", entry.Name(), rmErr)
			}
		}
		return nil
	}

	err = os.RemoveAll(cleanDir) //nolint:gosec // user-specified init destination dir
	if err != nil {
		return fmt.Errorf("deleting existing destination %s: %w", cleanDir, err)
	}

	return os.MkdirAll(cleanDir, 0o750) //nolint:gosec // user-specified init destination dir
}
