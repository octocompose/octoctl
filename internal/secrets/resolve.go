package secrets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	// ErrNotFound reports that no matching plaintext or encrypted secret file exists.
	ErrNotFound = errors.New("secret file not found")
	// ErrAmbiguousSecret reports that both plaintext and .age files exist for a secret path.
	ErrAmbiguousSecret = errors.New("both plaintext and encrypted secret exist")
	// ErrNoIdentities reports that decryption was attempted with no age identities loaded.
	ErrNoIdentities = errors.New("no age decryption identities available")
)

// Resolved describes a located secret file on disk and whether it requires age decryption.
type Resolved struct {
	Path      string
	Encrypted bool
}

// Resolve locates a secret file using per-target override precedence and .age auto-detection.
func Resolve(cwd string, target string, filePath string) (Resolved, error) {
	if filePath == "" {
		return Resolved{}, fmt.Errorf("%w: empty path", ErrNotFound)
	}

	var candidates []string
	if filepath.IsAbs(filePath) {
		candidates = []string{filepath.Clean(filePath)}
	} else {
		rel := filepath.Clean(filePath)
		if target != "" {
			inner, ok := strings.CutPrefix(filepath.ToSlash(rel), "octocompose/secrets/")
			if ok && inner != "" {
				targetPath := filepath.Join(cwd, "octocompose", "targets", target, "secrets", filepath.FromSlash(inner))
				candidates = append(candidates, targetPath)
			}
		}
		candidates = append(candidates, filepath.Join(cwd, rel))
	}

	for _, candidate := range candidates {
		resolved, found, err := probeSecret(candidate)
		if err != nil {
			return Resolved{}, err
		}
		if found {
			return resolved, nil
		}
	}

	return Resolved{}, fmt.Errorf("%w: %s", ErrNotFound, filePath)
}

// ResolveStrict locates a secret file without falling back from the target
// override to the root file: with a target, only the target candidate is
// probed (paths outside octocompose/secrets/ have no target override and resolve globally).
func ResolveStrict(cwd string, target string, filePath string) (Resolved, error) {
	if filePath == "" {
		return Resolved{}, fmt.Errorf("%w: empty path", ErrNotFound)
	}
	if target == "" {
		return Resolve(cwd, "", filePath)
	}

	rel := filepath.Clean(filePath)
	inner, ok := strings.CutPrefix(filepath.ToSlash(rel), "octocompose/secrets/")
	if !ok || inner == "" {
		return Resolve(cwd, "", filePath)
	}

	candidate := filepath.Join(cwd, "octocompose", "targets", target, "secrets", filepath.FromSlash(inner))
	resolved, found, err := probeSecret(candidate)
	if err != nil {
		return Resolved{}, err
	}
	if found {
		return resolved, nil
	}

	return Resolved{}, fmt.Errorf("%w: %s", ErrNotFound, candidate)
}

func probeSecret(base string) (Resolved, bool, error) {
	if strings.HasSuffix(base, ".age") {
		ok, err := fileExists(base)
		if err != nil {
			return Resolved{}, false, err
		}
		if !ok {
			return Resolved{}, false, nil
		}
		return Resolved{Path: base, Encrypted: true}, true, nil
	}

	plainExists, err := fileExists(base)
	if err != nil {
		return Resolved{}, false, err
	}

	agePath := base + ".age"
	ageExists, err := fileExists(agePath)
	if err != nil {
		return Resolved{}, false, err
	}

	if plainExists && ageExists {
		return Resolved{}, false, fmt.Errorf("%w: %s and %s", ErrAmbiguousSecret, base, agePath)
	}
	if ageExists {
		return Resolved{Path: agePath, Encrypted: true}, true, nil
	}
	if plainExists {
		return Resolved{Path: base, Encrypted: false}, true, nil
	}

	return Resolved{}, false, nil
}

func fileExists(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("stat %s: %w", path, err)
	}

	return !info.IsDir(), nil
}
