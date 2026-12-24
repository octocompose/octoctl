package shared

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"
)

// ParseVersion parses "<semver>/r<N>" or "<semver>" and enforces CUE import-path conformance.
func ParseVersion(raw string) (Version, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return Version{}, fmt.Errorf("%w: empty version", ErrInvalidVersion)
	}

	semPart, revPart, hasSlash := strings.Cut(trimmed, "/")
	err := ValidateVersionSegment(semPart)
	if err != nil {
		return Version{}, err
	}

	if !hasSlash {
		return Version{Semver: semPart}, nil
	}

	rev, err := parseRevision(revPart)
	if err != nil {
		return Version{}, err
	}

	return Version{Semver: semPart, Revision: rev}, nil
}

// ParseVersionArg parses a user-supplied "<semver>[/r<N>]" argument, suffixing
// missing minor/patch components first (v2 -> v2.0.0, v2.20 -> v2.20.0).
// Invalid input, build metadata and already-canonical versions fall through to
// ParseVersion unchanged, so on-disk state keeps parsing strictly via
// ParseVersion.
func ParseVersionArg(raw string) (Version, error) {
	trimmed := strings.TrimSpace(raw)
	semPart, revPart, hasSlash := strings.Cut(trimmed, "/")
	if semver.Build(semPart) == "" {
		canonical := semver.Canonical(semPart)
		if canonical != "" && canonical != semPart {
			if hasSlash {
				canonical += "/" + revPart
			}
			return ParseVersion(canonical)
		}
	}
	return ParseVersion(raw)
}

// ValidateVersionSegment enforces pure SemVer 2.0 (no build metadata) and CUE import-path conformance.
func ValidateVersionSegment(s string) error {
	if !semver.IsValid(s) || semver.Build(s) != "" {
		return fmt.Errorf("%w: %q is not a pure v-prefixed SemVer", ErrInvalidVersion, s)
	}
	// Require full major.minor.patch (e.g. v2.5.4, not v2 or v2.5).
	core := strings.TrimPrefix(s, "v")
	core, _, _ = strings.Cut(core, "-")
	if strings.Count(core, ".") != 2 {
		return fmt.Errorf("%w: %q must include major.minor.patch", ErrInvalidVersion, s)
	}

	var prevPunct bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		isPunct := c == '-' || c == '.' || c == '_'
		if !isAlphaNum && !isPunct {
			return fmt.Errorf("%w: %q contains non-CUE-conformant character %q", ErrInvalidVersion, s, c)
		}
		if isPunct && prevPunct {
			return fmt.Errorf("%w: %q contains adjacent punctuation", ErrInvalidVersion, s)
		}
		prevPunct = isPunct
	}

	return nil
}

// StepContext is the per-chart version context the engine pushes into a
// render for when-predicate evaluation. From/To are "<semver>/r<N>" version
// strings; empty means the render carries no version context.
type StepContext struct {
	From string
	To   string
}

// CompareVersion compares two chart versions using semver.Compare and integer r<N> tie-breaker.
func CompareVersion(a Version, b Version) int {
	c := semver.Compare(a.Semver, b.Semver)
	if c != 0 {
		return c
	}

	return cmp.Compare(a.Revision, b.Revision)
}

// DiscoverVersions finds all valid <semver>/r<N> directories under chartBaseDir sorted ascending.
func DiscoverVersions(chartBaseDir string) ([]Version, error) {
	semEntries, err := os.ReadDir(chartBaseDir)
	if err != nil {
		return nil, fmt.Errorf("reading chart dir %s: %w", chartBaseDir, err)
	}

	var versions []Version
	for _, semEntry := range semEntries {
		if !semEntry.IsDir() {
			continue
		}
		if ValidateVersionSegment(semEntry.Name()) != nil {
			continue
		}

		revEntries, err := os.ReadDir(filepath.Join(chartBaseDir, semEntry.Name()))
		if err != nil {
			return nil, fmt.Errorf("reading version dir %s: %w", semEntry.Name(), err)
		}
		for _, revEntry := range revEntries {
			if !revEntry.IsDir() {
				continue
			}
			rev, err := parseRevision(revEntry.Name())
			if err != nil {
				continue
			}
			versions = append(versions, Version{
				Semver:   semEntry.Name(),
				Revision: rev,
			})
		}
	}

	slices.SortFunc(versions, CompareVersion)
	return versions, nil
}

// LatestRevision returns the highest r<N> matching semverStr in versions.
func LatestRevision(versions []Version, semverStr string) (Version, bool) {
	var best Version
	found := false
	for _, v := range versions {
		if v.Semver != semverStr {
			continue
		}
		if !found || v.Revision > best.Revision {
			best = v
			found = true
		}
	}

	return best, found
}

func parseRevision(s string) (int, error) {
	if !strings.HasPrefix(s, "r") || len(s) < 2 || s[1] == '0' {
		return 0, fmt.Errorf("%w: invalid revision %q (expected r<N> with N>=1)", ErrInvalidVersion, s)
	}

	n, err := strconv.Atoi(s[1:])
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%w: invalid revision %q", ErrInvalidVersion, s)
	}

	return n, nil
}
