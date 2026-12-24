package shared

import (
	"context"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	octogit "github.com/octocompose/octo/git"
)

// ModuleRootPrefixes lists the accepted module-root subdirectory names in
// detection order.
var ModuleRootPrefixes = []string{ModuleRootPrefix, ModuleRootPrefixAlt}

// ParseTrailingVersion reports whether dir ends in <semver>/r<N>, returning the version.
func ParseTrailingVersion(dir string) (Version, bool) {
	cleaned := filepath.Clean(dir)
	revPart := filepath.Base(cleaned)
	semPart := filepath.Base(filepath.Dir(cleaned))
	ver, err := ParseVersion(semPart + "/" + revPart)
	if err != nil || ver.Revision < 1 {
		return Version{}, false
	}

	return ver, true
}

// FindChartRepoRoot walks up from dir and returns the nearest directory holding
// cue.mod/module.cue, including the vendor module roots <dir>/octo and
// <dir>/.octo. Returns "" when no module root is found.
func FindChartRepoRoot(dir string) string {
	cur := filepath.Clean(dir)
	for {
		_, err := os.Stat(filepath.Join(cur, CueModDir, "module.cue")) //nolint:gosec // walking up from user cwd to locate module root
		if err == nil {
			return cur
		}
		for _, prefix := range ModuleRootPrefixes {
			_, err = os.Stat(filepath.Join(cur, filepath.FromSlash(prefix), CueModDir, "module.cue")) //nolint:gosec // walking up from user cwd to locate module root
			if err == nil {
				return filepath.Join(cur, filepath.FromSlash(prefix))
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

// ShortRev truncates a revision for display.
func ShortRev(rev string) string {
	if len(rev) > 12 {
		return rev[:12]
	}

	return rev
}

// ParseRepoFromURL splits a git remote URL (SSH or HTTPS) into its host and
// owner/repo ("" for both when the URL has no recognizable host).
func ParseRepoFromURL(rawURL string) (string, string) {
	trimmed := strings.TrimSpace(rawURL)
	after, ok := strings.CutPrefix(trimmed, "git@")
	if ok {
		host, p, hasColon := strings.Cut(after, ":")
		if hasColon && host != "" {
			return host, strings.TrimSuffix(strings.Trim(p, "/"), ".git")
		}
	}

	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err == nil && u.Scheme != "file" && u.Host != "" {
			return u.Hostname(), strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
		}
	}

	return "", ""
}

// ChartVersionDirs lists every apps/<name>/<semver>/r<N> dir under moduleRoot
// on disk (vendor module roots keep versions directly under the module root).
func ChartVersionDirs(moduleRoot string) ([]string, error) {
	appsDir := filepath.Join(moduleRoot, AppsDir)
	if _, err := os.Stat(appsDir); err != nil {
		appsDir = moduleRoot
	}

	var dirs []string
	err := filepath.WalkDir(appsDir, func(dir string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) && dir == appsDir {
				return nil
			}
			return walkErr
		}
		if !d.IsDir() {
			return nil
		}
		versions, discErr := DiscoverVersions(dir)
		if discErr != nil {
			return discErr
		}
		for _, v := range versions {
			dirs = append(dirs, filepath.Join(dir, v.Semver, fmt.Sprintf("r%d", v.Revision)))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(dirs)
	return dirs, nil
}

// DetectModuleRoot returns the git-root-relative module-root prefix at rev
// ("" or an entry of ModuleRootPrefixes).
func DetectModuleRoot(ctx context.Context, repoDir string, rev string) (string, error) {
	ok, err := octogit.PathExists(ctx, repoDir, rev, CueModDir+"/module.cue")
	if err != nil {
		return "", err
	}
	if ok {
		return "", nil
	}
	for _, prefix := range ModuleRootPrefixes {
		ok, err = octogit.PathExists(ctx, repoDir, rev, prefix+"/"+CueModDir+"/module.cue")
		if err != nil {
			return "", err
		}
		if ok {
			return prefix, nil
		}
	}
	return "", fmt.Errorf("%w: no cue.mod/module.cue at git root or under %s/ at %s",
		ErrNotFound, strings.Join(ModuleRootPrefixes, "/ or "), rev)
}

// DiscoverVersionsAt lists <semver>/r<N> directories under subpath in revision.
func DiscoverVersionsAt(ctx context.Context, repoDir string, revision string, subpath string) ([]Version, error) {
	semvers, err := octogit.ListDirs(ctx, repoDir, revision, subpath)
	if err != nil {
		return nil, fmt.Errorf("listing versions at %s (%s): %w", revision, subpath, err)
	}

	var versions []Version
	for _, sem := range semvers {
		revs, err := octogit.ListDirs(ctx, repoDir, revision, PrefixPath(subpath, sem))
		if err != nil {
			return nil, err
		}
		for _, rev := range revs {
			ver, parseErr := ParseVersion(sem + "/" + rev)
			if parseErr != nil || ver.Revision < 1 {
				continue
			}
			versions = append(versions, ver)
		}
	}

	slices.SortFunc(versions, CompareVersion)
	return versions, nil
}
