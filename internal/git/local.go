package git

import (
	"context"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/octocompose/octoctl/internal/shared"
)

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
		_, err := os.Stat(filepath.Join(cur, shared.CueModDir, "module.cue")) //nolint:gosec // walking up from user cwd to locate module root
		if err == nil {
			return cur
		}
		for _, prefix := range ModuleRootPrefixes {
			_, err = os.Stat(filepath.Join(cur, filepath.FromSlash(prefix), shared.CueModDir, "module.cue")) //nolint:gosec // walking up from user cwd to locate module root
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

// ConfigValue returns a git config value for dir ("" when unset or git fails).
func ConfigValue(ctx context.Context, dir string, key string) string {
	cmd := exec.CommandContext(ctx, "git", "config", "--get", key) //nolint:gosec // reads git config key
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(out))
}

// ShowToplevel returns the absolute git root of the repository containing dir.
func ShowToplevel(ctx context.Context, dir string) (string, error) {
	out, err := Run(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// CommandSucceeds reports whether a git command in dir exits zero.
func CommandSucceeds(ctx context.Context, dir string, args ...string) bool {
	_, err := Run(ctx, dir, args...)
	return err == nil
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

// ResolveMergeBaseBranch picks the merge/publish base branch: the explicit
// base, the PR base, or the remote's HEAD branch, defaulting to main.
func ResolveMergeBaseBranch(ctx context.Context, repoDir string, remote string, explicitBase string, prBase string) string {
	b := strings.TrimSpace(explicitBase)
	if b != "" {
		return b
	}
	b = strings.TrimSpace(prBase)
	if b != "" {
		return b
	}

	out, err := Run(ctx, repoDir, "symbolic-ref", "--short", fmt.Sprintf("refs/remotes/%s/HEAD", remote))
	if err == nil {
		ref := strings.TrimSpace(string(out))
		branch, ok := strings.CutPrefix(ref, remote+"/")
		if ok && branch != "" {
			return branch
		}
	}

	return "main"
}

// ChartVersionDirs lists every apps/<name>/<semver>/r<N> dir under moduleRoot
// on disk (vendor module roots keep versions directly under the module root).
func ChartVersionDirs(moduleRoot string) ([]string, error) {
	appsDir := filepath.Join(moduleRoot, shared.AppsDir)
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
