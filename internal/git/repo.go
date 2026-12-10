package git

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/octocompose/octoctl/internal/shared"
)

// ModuleRootPrefix is the canonical module-root subdirectory for vendor repos; ModuleRootPrefixAlt is accepted as an alias.
const (
	ModuleRootPrefix    = shared.ModuleRootPrefix
	ModuleRootPrefixAlt = shared.ModuleRootPrefixAlt
)

// ModuleRootPrefixes lists the accepted module-root subdirectory names in
// detection order.
var ModuleRootPrefixes = []string{ModuleRootPrefix, ModuleRootPrefixAlt}

// DetectModuleRoot returns the git-root-relative module-root prefix at rev ("" or an entry of ModuleRootPrefixes).
func DetectModuleRoot(ctx context.Context, repoDir string, rev string) (string, error) {
	ok, err := PathExistsAt(ctx, repoDir, rev, "cue.mod/module.cue")
	if err != nil {
		return "", err
	}
	if ok {
		return "", nil
	}
	for _, prefix := range ModuleRootPrefixes {
		ok, err = PathExistsAt(ctx, repoDir, rev, prefix+"/cue.mod/module.cue")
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

// PrefixPath joins a module-root prefix onto a module-relative git path (prefix "" is the identity).
func PrefixPath(prefix string, path string) string {
	return shared.PrefixPath(prefix, path)
}

// DefaultCacheDir returns the default local cache directory for cloned chart repositories.
func DefaultCacheDir() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("resolving user cache dir: %w", err)
	}

	return filepath.Join(dir, "octocompose", "repos"), nil
}

// RepoCacheDir returns the local clone directory for repo inside cacheDir.
func RepoCacheDir(cacheDir string, repo string) string {
	return filepath.Join(cacheDir, filepath.FromSlash(repo))
}

// HasCommit reports whether repoDir already has commit revision locally.
func HasCommit(ctx context.Context, repoDir string, revision string) bool {
	if revision == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(repoDir, ".git"))
	if err != nil {
		return false
	}
	_, err = runGit(ctx, repoDir, "cat-file", "-e", revision+"^{commit}")
	return err == nil
}

// Sync clones (blobless sparse) or fetches repo from cloneURL and returns its cache dir, branch, and HEAD SHA.
func Sync(ctx context.Context, cacheDir string, repo string, cloneURL string, branch string) (string, string, string, error) {
	return syncRepo(ctx, cacheDir, repo, cloneURL, branch, false)
}

// SyncWithTags is Sync but also fetches all tags, for whole-repo verification.
func SyncWithTags(ctx context.Context, cacheDir string, repo string, cloneURL string, branch string) (string, string, string, error) {
	return syncRepo(ctx, cacheDir, repo, cloneURL, branch, true)
}

func syncRepo(ctx context.Context, cacheDir string, repo string, cloneURL string, branch string, withTags bool) (string, string, string, error) {
	repoDir := RepoCacheDir(cacheDir, repo)
	gitDir := filepath.Join(repoDir, ".git")

	_, err := os.Stat(gitDir)
	if err != nil {
		err = os.MkdirAll(filepath.Dir(repoDir), 0o750)
		if err != nil {
			return "", "", "", fmt.Errorf("creating repo cache parent: %w", err)
		}

		args := []string{"clone", "--filter=blob:none", "--no-checkout", "--sparse"}
		if branch != "" {
			args = append(args, "--branch", branch)
		}
		args = append(args, cloneURL, repoDir)

		_, err = runGit(ctx, "", args...)
		if err != nil {
			return "", "", "", fmt.Errorf("cloning %s: %w", redactURL(cloneURL), err)
		}
	} else {
		_, err = runGit(ctx, repoDir, "remote", "set-url", "origin", cloneURL)
		if err != nil {
			return "", "", "", fmt.Errorf("updating origin URL: %w", err)
		}

		fetchArgs := []string{"fetch", "--filter=blob:none", "origin"}
		if withTags {
			fetchArgs = append(fetchArgs, "--tags")
		}
		if branch != "" {
			fetchArgs = append(fetchArgs, branch)
		}
		_, err = runGit(ctx, repoDir, fetchArgs...)
		if err != nil {
			return "", "", "", fmt.Errorf("fetching %s: %w", redactURL(cloneURL), err)
		}
	}

	if branch == "" {
		branch = detectDefaultBranch(ctx, repoDir)
	}

	revRef := "refs/remotes/origin/" + branch
	shaBytes, err := runGit(ctx, repoDir, "rev-parse", revRef)
	if err != nil {
		shaBytes, err = runGit(ctx, repoDir, "rev-parse", "FETCH_HEAD")
		if err != nil {
			shaBytes, err = runGit(ctx, repoDir, "rev-parse", "HEAD")
			if err != nil {
				return "", "", "", fmt.Errorf("resolving revision for %s: %w", repo, err)
			}
		}
	}

	return repoDir, branch, strings.TrimSpace(string(shaBytes)), nil
}

// Checkout detaches repoDir at revision with sparse-checkout of cue.mod, signers, library, their module-root counterparts, and extraPaths.
func Checkout(ctx context.Context, repoDir string, revision string, extraPaths ...string) error {
	paths := []string{shared.CueModDir, shared.SignersDir, shared.LibraryDir}
	for _, prefix := range ModuleRootPrefixes {
		paths = append(paths, prefix+"/cue.mod", prefix+"/signers", prefix+"/library")
	}
	for _, p := range extraPaths {
		cleaned := strings.Trim(filepath.ToSlash(p), "/")
		if cleaned != "" && !slices.Contains(paths, cleaned) {
			paths = append(paths, cleaned)
		}
	}

	sparseArgs := append([]string{"sparse-checkout", "set", "--cone"}, paths...)
	_, err := runGit(ctx, repoDir, sparseArgs...)
	if err != nil {
		return fmt.Errorf("configuring sparse checkout: %w", err)
	}

	_, err = runGit(ctx, repoDir, "checkout", "--detach", "--force", revision)
	if err != nil {
		return fmt.Errorf("checking out %s: %w", revision, err)
	}

	return nil
}

// PathExistsAt reports whether path exists in revision's tree without downloading blobs.
func PathExistsAt(ctx context.Context, repoDir string, revision string, path string) (bool, error) {
	cleaned := strings.Trim(filepath.ToSlash(path), "/")
	out, err := runGit(ctx, repoDir, "ls-tree", "--name-only", revision, "--", cleaned)
	if err != nil {
		return false, fmt.Errorf("checking %s at %s: %w", cleaned, revision, err)
	}

	return strings.TrimSpace(string(out)) != "", nil
}

// TreeHash returns the Git tree object hash for path at rev (via git rev-parse <rev>:<path>).
func TreeHash(ctx context.Context, repoDir string, rev string, path string) (string, error) {
	cleaned := strings.Trim(filepath.ToSlash(path), "/")
	out, err := runGit(ctx, repoDir, "rev-parse", rev+":"+cleaned)
	if err != nil {
		return "", fmt.Errorf("resolving tree hash %s:%s: %w", rev, cleaned, err)
	}

	return strings.TrimSpace(string(out)), nil
}

// DiscoverVersionsAt lists <semver>/r<N> directories under subpath in revision without downloading blobs.
func DiscoverVersionsAt(ctx context.Context, repoDir string, revision string, subpath string) ([]Version, error) {
	prefix := strings.Trim(filepath.ToSlash(subpath), "/")
	args := []string{"ls-tree", "-r", "-d", "--name-only", revision}
	if prefix != "" {
		args = append(args, "--", prefix)
	}

	out, err := runGit(ctx, repoDir, args...)
	if err != nil {
		return nil, fmt.Errorf("listing versions at %s (%s): %w", revision, subpath, err)
	}

	var versions []Version
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		rel := line
		if prefix != "" {
			var ok bool
			rel, ok = strings.CutPrefix(line, prefix+"/")
			if !ok {
				continue
			}
		}
		if strings.Count(rel, "/") != 1 {
			continue
		}
		ver, parseErr := ParseVersion(rel)
		if parseErr != nil || ver.Revision < 1 {
			continue
		}
		versions = append(versions, ver)
	}

	slices.SortFunc(versions, CompareVersion)
	return versions, nil
}

func detectDefaultBranch(ctx context.Context, repoDir string) string {
	out, err := runGit(ctx, repoDir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	if err == nil {
		ref := strings.TrimSpace(string(out))
		branch, ok := strings.CutPrefix(ref, "origin/")
		if ok && branch != "" {
			return branch
		}
	}

	out, err = runGit(ctx, repoDir, "symbolic-ref", "--short", "HEAD")
	if err == nil && strings.TrimSpace(string(out)) != "" {
		return strings.TrimSpace(string(out))
	}

	return "main"
}

// Run executes git with args in dir ("" for the current directory) and returns stdout. Errors never carry the git exit code.
func Run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return runGit(ctx, dir, args...)
}

func runGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // executes git CLI
	if dir != "" {
		cmd.Dir = dir
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		// Deliberately drop *exec.ExitError so git failures exit octoctl with 1
		// instead of leaking git's exit code (engine pass-through keeps its own).
		redacted := make([]string, len(args))
		for i, a := range args {
			redacted[i] = redactURL(a)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("git %s: %s", strings.Join(redacted, " "), msg)
		}
		errStr := err.Error()
		return nil, fmt.Errorf("git %s: %s", strings.Join(redacted, " "), errStr)
	}

	return stdout.Bytes(), nil
}

// redactURL strips userinfo credentials from a URL so errors never carry them.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = nil
	return u.String()
}
