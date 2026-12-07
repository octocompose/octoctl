package octo

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ReadVar reads a single trimmed value from targetDir/name, returning "" if absent.
func ReadVar(targetDir string, name string) (string, error) {
	if targetDir == "" {
		return "", nil
	}

	path := filepath.Join(targetDir, name)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("reading target var %s: %w", path, err)
	}

	return strings.TrimSpace(string(data)), nil
}

// WriteVar writes value (plus trailing newline) atomically to targetDir/name.
func WriteVar(targetDir string, name string, value string) error {
	if targetDir == "" {
		return fmt.Errorf("target directory is required")
	}

	err := os.MkdirAll(targetDir, 0o750)
	if err != nil {
		return fmt.Errorf("creating target dir %s: %w", targetDir, err)
	}

	tmp, err := os.CreateTemp(targetDir, ".var-*")
	if err != nil {
		return fmt.Errorf("creating temp file in %s: %w", targetDir, err)
	}
	tmpPath := tmp.Name()

	_, err = tmp.WriteString(strings.TrimSpace(value) + "\n")
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("writing target var %s: %w", name, err)
	}

	err = tmp.Chmod(0o600)
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod target var %s: %w", name, err)
	}

	err = tmp.Close()
	if err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("closing target var %s: %w", name, err)
	}

	dest := filepath.Join(targetDir, name)
	err = os.Rename(tmpPath, dest)
	if err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("renaming target var %s: %w", dest, err)
	}

	return nil
}
