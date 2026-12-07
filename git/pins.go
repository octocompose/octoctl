package git

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SourcePin records a pinned Git repository under octocompose/sources/<repo>/{url,branch,revision}.
type SourcePin struct {
	URL      string
	Branch   string
	Revision string
}

// ReadSourcePin reads octocompose/sources/<repo>/{url,branch,revision} under cwd.
func ReadSourcePin(cwd string, repo string) (SourcePin, error) {
	dir := filepath.Join(cwd, "octocompose", "sources", filepath.FromSlash(repo))

	urlVal, err := readPinFile(filepath.Join(dir, "url"))
	if err != nil {
		return SourcePin{}, err
	}
	branchVal, err := readPinFile(filepath.Join(dir, "branch"))
	if err != nil {
		return SourcePin{}, err
	}
	revVal, err := readPinFile(filepath.Join(dir, "revision"))
	if err != nil {
		return SourcePin{}, err
	}

	return SourcePin{
		URL:      urlVal,
		Branch:   branchVal,
		Revision: revVal,
	}, nil
}

// WriteSourcePin atomically writes octocompose/sources/<repo>/{url,branch,revision} under cwd.
func WriteSourcePin(cwd string, repo string, pin SourcePin) error {
	if pin.URL == "" || pin.Branch == "" || pin.Revision == "" {
		return fmt.Errorf("source pin requires url, branch, and revision")
	}

	dir := filepath.Join(cwd, "octocompose", "sources", filepath.FromSlash(repo))
	err := os.MkdirAll(dir, 0o750)
	if err != nil {
		return fmt.Errorf("creating source pin dir %s: %w", dir, err)
	}

	for name, val := range map[string]string{
		"url":      pin.URL,
		"branch":   pin.Branch,
		"revision": pin.Revision,
	} {
		err = writePinFile(filepath.Join(dir, name), val)
		if err != nil {
			return err
		}
	}

	return nil
}

// ReadTargetVersion reads the pinned chart version under octocompose/targets/<target>/versions/<repo>/<subpath>.
func ReadTargetVersion(cwd string, target string, repo string, subpath string) (Version, error) {
	p := targetVersionPath(cwd, target, repo, subpath)
	raw, err := readPinFile(p)
	if err != nil {
		return Version{}, err
	}

	ver, err := ParseVersion(raw)
	if err != nil {
		return Version{}, fmt.Errorf("parsing pinned version in %s: %w", p, err)
	}
	if ver.Revision == 0 {
		return Version{}, fmt.Errorf("%w: pinned version %q in %s must include /r<N>", ErrInvalidVersion, raw, p)
	}

	return ver, nil
}

// WriteTargetVersion atomically writes the pinned chart version for target under versions/.
func WriteTargetVersion(cwd string, target string, repo string, subpath string, ver Version) error {
	if ver.Semver == "" || ver.Revision < 1 {
		return fmt.Errorf("%w: version %q must include <semver>/r<N>", ErrInvalidVersion, ver.String())
	}

	p := targetVersionPath(cwd, target, repo, subpath)
	err := os.MkdirAll(filepath.Dir(p), 0o750)
	if err != nil {
		return fmt.Errorf("creating version pin dir: %w", err)
	}

	return writePinFile(p, ver.String())
}

func targetVersionPath(cwd string, target string, repo string, subpath string) string {
	base := filepath.Join(cwd, "octocompose", "targets", target, "versions", filepath.FromSlash(repo))
	if subpath == "" {
		return filepath.Join(base, "version")
	}

	return filepath.Join(base, filepath.FromSlash(subpath))
}

func readPinFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %s", ErrNotFound, path)
		}
		return "", fmt.Errorf("reading %s: %w", path, err)
	}

	return strings.TrimSpace(string(data)), nil
}

func writePinFile(path string, value string) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".pin-*")
	if err != nil {
		return fmt.Errorf("creating temp pin file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()

	_, err = tmp.WriteString(strings.TrimSpace(value) + "\n")
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("writing %s: %w", path, err)
	}

	err = tmp.Chmod(0o600)
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod %s: %w", path, err)
	}

	err = tmp.Close()
	if err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("closing %s: %w", path, err)
	}

	err = os.Rename(tmpPath, path)
	if err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("renaming %s: %w", path, err)
	}

	return nil
}
