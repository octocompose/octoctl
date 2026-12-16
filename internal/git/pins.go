package git

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/octocompose/octoctl/internal/lock"
	"github.com/octocompose/octoctl/internal/shared"
)

// SourcePin records a pinned Git repository under octocompose/sources/<repo>/; Aliases lists vanity prefixes resolving to it.
type SourcePin struct {
	URL         string
	Branch      string
	Revision    string
	SignersHash string
	Aliases     []string
}

// ReadSourcePin reads octocompose/sources/<repo>/{url,branch,revision,signers-hash} under cwd.
func ReadSourcePin(cwd string, repo string) (SourcePin, error) {
	dir := filepath.Join(cwd, shared.DeploymentDir, shared.SourcesDir, filepath.FromSlash(repo))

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
	signersHash, err := readPinFile(filepath.Join(dir, "signers-hash"))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return SourcePin{}, err
	}
	aliases, err := readAliasesFile(filepath.Join(dir, "aliases"))
	if err != nil {
		return SourcePin{}, err
	}

	return SourcePin{
		URL:         urlVal,
		Branch:      branchVal,
		Revision:    revVal,
		SignersHash: signersHash,
		Aliases:     aliases,
	}, nil
}

// deploymentLock serializes the writers of one deployment's octocompose/ tree.
func deploymentLock(cwd string) (*lock.Lock, error) {
	dir := filepath.Join(cwd, shared.DeploymentDir)
	err := os.MkdirAll(dir, 0o750)
	if err != nil {
		return nil, fmt.Errorf("creating deployment dir %s: %w", dir, err)
	}

	return lock.Wait(filepath.Join(dir, ".lock"))
}

// WriteSourcePin atomically writes octocompose/sources/<repo>/{url,branch,revision} (and optional signers-hash) under cwd.
func WriteSourcePin(cwd string, repo string, pin SourcePin) error {
	if pin.URL == "" || pin.Branch == "" || pin.Revision == "" {
		return fmt.Errorf("source pin requires url, branch, and revision")
	}

	l, err := deploymentLock(cwd)
	if err != nil {
		return err
	}
	defer func() { _ = l.Release() }()

	dir := filepath.Join(cwd, shared.DeploymentDir, shared.SourcesDir, filepath.FromSlash(repo))
	err = os.MkdirAll(dir, 0o750)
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

	hashPath := filepath.Join(dir, "signers-hash")
	if strings.TrimSpace(pin.SignersHash) != "" {
		err = writePinFile(hashPath, pin.SignersHash)
		if err != nil {
			return err
		}
	} else {
		rmErr := os.Remove(hashPath)
		if rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return rmErr
		}
	}

	aliasesPath := filepath.Join(dir, "aliases")
	if len(pin.Aliases) > 0 {
		err = writePinFile(aliasesPath, strings.Join(pin.Aliases, "\n"))
		if err != nil {
			return err
		}
	} else {
		rmErr := os.Remove(aliasesPath)
		if rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return rmErr
		}
	}

	return nil
}

// ListSourcePins returns all pinned chart sources under octocompose/sources/, keyed by slash-separated repo path.
func ListSourcePins(cwd string) (map[string]SourcePin, error) {
	sourcesPath := filepath.Join(cwd, shared.DeploymentDir, shared.SourcesDir)
	pins := map[string]SourcePin{}

	err := filepath.WalkDir(sourcesPath, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) && p == sourcesPath {
				return nil
			}
			return walkErr
		}
		if !d.IsDir() || p == sourcesPath {
			return nil
		}

		urlVal, err := readPinFile(filepath.Join(p, "url"))
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			return err
		}
		branchVal, err := readPinFile(filepath.Join(p, "branch"))
		if err != nil {
			return err
		}
		revVal, err := readPinFile(filepath.Join(p, "revision"))
		if err != nil {
			return err
		}
		signersHash, err := readPinFile(filepath.Join(p, "signers-hash"))
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		aliases, err := readAliasesFile(filepath.Join(p, "aliases"))
		if err != nil {
			return err
		}

		repo, err := filepath.Rel(sourcesPath, p)
		if err != nil {
			return err
		}
		pins[filepath.ToSlash(repo)] = SourcePin{
			URL:         urlVal,
			Branch:      branchVal,
			Revision:    revVal,
			SignersHash: signersHash,
			Aliases:     aliases,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return pins, nil
}

// TargetVersion pairs a pinned chart version with the target it is deployed under.
type TargetVersion struct {
	Target  string
	Subpath string
	Version Version
}

// ListTargetVersions returns all pinned chart versions for repo across octocompose/targets/*/versions/<repo>/.
func ListTargetVersions(cwd string, repo string) ([]TargetVersion, error) {
	targetsPath := filepath.Join(cwd, shared.DeploymentDir, shared.TargetsDir)
	entries, err := os.ReadDir(targetsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading targets dir %s: %w", targetsPath, err)
	}

	var out []TargetVersion
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		base := filepath.Join(targetsPath, entry.Name(), "versions", filepath.FromSlash(repo))
		err = filepath.WalkDir(base, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if errors.Is(walkErr, os.ErrNotExist) && p == base {
					return nil
				}
				return walkErr
			}
			if d.IsDir() {
				return nil
			}

			raw, err := readPinFile(p)
			if err != nil {
				return err
			}
			ver, err := ParseVersion(raw)
			if err != nil {
				return fmt.Errorf("parsing pinned version in %s: %w", p, err)
			}
			rel, err := filepath.Rel(base, p)
			if err != nil {
				return err
			}
			out = append(out, TargetVersion{Target: entry.Name(), Subpath: filepath.ToSlash(rel), Version: ver})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	slices.SortFunc(out, func(a, b TargetVersion) int {
		c := strings.Compare(a.Target, b.Target)
		if c != 0 {
			return c
		}
		return strings.Compare(a.Subpath, b.Subpath)
	})

	return out, nil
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

	l, err := deploymentLock(cwd)
	if err != nil {
		return err
	}
	defer func() { _ = l.Release() }()

	p := targetVersionPath(cwd, target, repo, subpath)
	err = os.MkdirAll(filepath.Dir(p), 0o750)
	if err != nil {
		return fmt.Errorf("creating version pin dir: %w", err)
	}

	return writePinFile(p, ver.String())
}

func targetVersionPath(cwd string, target string, repo string, subpath string) string {
	base := filepath.Join(cwd, shared.DeploymentDir, shared.TargetsDir, target, "versions", filepath.FromSlash(repo))
	if subpath == "" {
		return filepath.Join(base, "version")
	}

	return filepath.Join(base, filepath.FromSlash(subpath))
}

// readAliasesFile reads a newline-separated aliases file; missing file means no aliases.
func readAliasesFile(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out, nil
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
