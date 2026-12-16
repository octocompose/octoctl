package git

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	git "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/config"
	"github.com/go-git/go-git/v6/plumbing"

	"github.com/octocompose/octoctl/internal/lock"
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

// Cache is an opened local chart-repo cache entry (a go-git repository handle).
type Cache struct {
	Dir  string
	repo *git.Repository
}

// OpenCache opens the git repository at dir.
func OpenCache(dir string) (*Cache, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, err
	}
	return &Cache{Dir: dir, repo: repo}, nil
}

// DetectModuleRoot returns the git-root-relative module-root prefix at rev ("" or an entry of ModuleRootPrefixes).
func DetectModuleRoot(ctx context.Context, repoDir string, rev string) (string, error) {
	return cacheOp(ctx, repoDir, false, func(c *Cache) (string, error) { return c.DetectModuleRoot(ctx, rev) })
}

// DetectModuleRoot is the Cache method form of DetectModuleRoot.
func (c *Cache) DetectModuleRoot(ctx context.Context, rev string) (string, error) {
	ok, err := c.PathExistsAt(ctx, rev, "cue.mod/module.cue")
	if err != nil {
		return "", err
	}
	if ok {
		return "", nil
	}
	for _, prefix := range ModuleRootPrefixes {
		ok, err = c.PathExistsAt(ctx, rev, prefix+"/cue.mod/module.cue")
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
	c, err := cacheOp(ctx, repoDir, false, func(c *Cache) (*Cache, error) { return c, nil })
	if err != nil {
		return false
	}
	return c.HasCommit(ctx, revision)
}

// HasCommit is the Cache method form of HasCommit (git cat-file -e rev^{commit}).
func (c *Cache) HasCommit(ctx context.Context, revision string) bool {
	if revision == "" {
		return false
	}
	h, err := c.repo.ResolveRevision(plumbing.Revision(revision + "^{commit}"))
	if err != nil {
		h, err = c.repo.ResolveRevision(plumbing.Revision(revision))
		if err != nil {
			return false
		}
	}
	_, err = c.repo.CommitObject(*h)
	return err == nil
}

// Sync clones (full, no checkout) or fetches repo from cloneURL and returns its cache dir, branch, and HEAD SHA.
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

	err := os.MkdirAll(filepath.Dir(repoDir), 0o750)
	if err != nil {
		return "", "", "", fmt.Errorf("creating repo cache parent: %w", err)
	}

	l, err := lock.Exclusive(ctx, repoDir+".lock")
	if err != nil {
		return "", "", "", err
	}
	defer func() { _ = l.Release() }()

	_, err = os.Stat(gitDir)
	if err != nil {
		// go-git has no partial-clone filters: plain full clone, no checkout.
		// Sparse materialization happens in Checkout.
		cloneOpts := &git.CloneOptions{
			URL:        applyInsteadOf("", cloneURL),
			NoCheckout: true,
			Tags:       plumbing.TagFollowing,
		}
		if withTags {
			cloneOpts.Tags = plumbing.AllTags
		}
		if branch != "" {
			cloneOpts.ReferenceName = plumbing.NewBranchReferenceName(branch)
			cloneOpts.SingleBranch = true
		}
		_, err = git.PlainCloneContext(ctx, repoDir, cloneOpts)
		if err != nil {
			return "", "", "", fmt.Errorf("cloning %s: %w", redactURL(cloneURL), err)
		}
	} else {
		r, err := openRepo(repoDir)
		if err != nil {
			return "", "", "", err
		}
		cfg, err := r.Config()
		if err != nil {
			return "", "", "", err
		}
		if cfg.Remotes["origin"] == nil {
			cfg.Remotes["origin"] = &config.RemoteConfig{Name: "origin"}
		}
		cfg.Remotes["origin"].URLs = []string{cloneURL}
		err = r.SetConfig(cfg)
		if err != nil {
			return "", "", "", fmt.Errorf("updating origin URL: %w", err)
		}

		fetchOpts := &git.FetchOptions{RemoteName: "origin", Tags: plumbing.TagFollowing}
		if withTags {
			fetchOpts.Tags = plumbing.AllTags
		}
		if branch != "" {
			fetchOpts.RefSpecs = []config.RefSpec{
				config.RefSpec("+refs/heads/*:refs/remotes/origin/*"),
				config.RefSpec("+refs/heads/" + branch + ":refs/remotes/origin/" + branch),
			}
		}
		err = r.FetchContext(ctx, fetchOpts)
		if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
			return "", "", "", fmt.Errorf("fetching %s: %w", redactURL(cloneURL), err)
		}
	}

	if branch == "" {
		branch = defaultBranchOf(repoDir, "origin")
	}

	r, err := openRepo(repoDir)
	if err != nil {
		return "", "", "", err
	}
	revRef := plumbing.ReferenceName("refs/remotes/origin/" + branch)
	sha, err := r.Reference(revRef, true)
	if err != nil {
		sha, err = r.Reference("FETCH_HEAD", true)
		if err != nil {
			sha, err = r.Head()
			if err != nil {
				return "", "", "", fmt.Errorf("resolving revision for %s: %w", repo, err)
			}
		}
	}

	return repoDir, branch, sha.Hash().String(), nil
}

// Checkout detaches repoDir at revision with a sparse checkout of cue.mod, signers, packages, their module-root counterparts, and extraPaths.
func Checkout(ctx context.Context, repoDir string, revision string, extraPaths ...string) error {
	return cacheOpErr(ctx, repoDir, true, func(c *Cache) error { return c.Checkout(ctx, revision, extraPaths...) })
}

// Checkout is the Cache method form of Checkout: it resets the sparse set on
// every call, so callers with several chart paths from one revision must pass
// them all in one call.
func (c *Cache) Checkout(ctx context.Context, revision string, extraPaths ...string) error {
	paths := []string{shared.CueModDir, shared.SignersDir, shared.PackagesDir, shared.FeaturesDir}
	for _, prefix := range ModuleRootPrefixes {
		paths = append(paths,
			prefix+"/"+shared.CueModDir,
			prefix+"/"+shared.SignersDir,
			prefix+"/"+shared.PackagesDir,
			prefix+"/"+shared.FeaturesDir,
		)
	}
	for _, p := range extraPaths {
		cleaned := strings.Trim(filepath.ToSlash(p), "/")
		if cleaned != "" && !slices.Contains(paths, cleaned) {
			paths = append(paths, cleaned)
		}
	}

	h, err := resolveHash(c.repo, revision)
	if err != nil {
		return err
	}
	// Detach HEAD at the revision, then hard-reset the worktree with the
	// sparse dir set (skip validation: the default set lists module-root
	// variants that need not exist in every tree).
	err = c.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, h))
	if err != nil {
		return fmt.Errorf("detaching HEAD at %s: %w", revision, err)
	}
	w, err := c.repo.Worktree()
	if err != nil {
		return err
	}
	err = w.Reset(&git.ResetOptions{
		Mode:                    git.HardReset,
		SparseDirs:              paths,
		SkipSparseDirValidation: true,
	})
	if err != nil {
		return fmt.Errorf("checking out %s: %w", revision, err)
	}
	return nil
}

// CheckoutFull detaches repoDir at revision with the full tree materialized
// (git sparse-checkout disable + checkout --detach --force rev).
func CheckoutFull(ctx context.Context, repoDir string, revision string) error {
	return cacheOpErr(ctx, repoDir, true, func(c *Cache) error {
		h, err := resolveHash(c.repo, revision)
		if err != nil {
			return err
		}
		w, err := c.repo.Worktree()
		if err != nil {
			return err
		}
		err = c.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, h))
		if err != nil {
			return err
		}
		err = w.Reset(&git.ResetOptions{Mode: git.HardReset})
		if err != nil {
			return fmt.Errorf("checking out %s: %w", revision, err)
		}
		return nil
	})
}

// PathExistsAt reports whether path exists in revision's tree.
func PathExistsAt(ctx context.Context, repoDir string, revision string, path string) (bool, error) {
	return cacheOp(ctx, repoDir, false, func(c *Cache) (bool, error) { return c.PathExistsAt(ctx, revision, path) })
}

// PathExistsAt is the Cache method form of PathExistsAt.
func (c *Cache) PathExistsAt(ctx context.Context, revision string, path string) (bool, error) {
	tree, err := treeAt(c.repo, revision)
	if err != nil {
		return false, fmt.Errorf("checking %s at %s: %w", strings.Trim(path, "/"), revision, err)
	}
	cleaned := strings.Trim(filepath.ToSlash(path), "/")
	if cleaned == "" {
		return true, nil
	}
	_, err = tree.FindEntry(cleaned)
	return err == nil, nil
}

// TreeHash returns the Git tree object hash for path at rev (git rev-parse rev:path).
func TreeHash(ctx context.Context, repoDir string, rev string, path string) (string, error) {
	return cacheOp(ctx, repoDir, false, func(c *Cache) (string, error) { return c.TreeHash(ctx, rev, path) })
}

// TreeHash is the Cache method form of TreeHash.
func (c *Cache) TreeHash(ctx context.Context, rev string, path string) (string, error) {
	tree, err := treeAt(c.repo, rev)
	if err != nil {
		return "", fmt.Errorf("resolving tree hash %s:%s: %w", rev, path, err)
	}
	cleaned := strings.Trim(filepath.ToSlash(path), "/")
	if cleaned == "" {
		return tree.Hash.String(), nil
	}
	entry, err := tree.FindEntry(cleaned)
	if err != nil {
		return "", fmt.Errorf("resolving tree hash %s:%s: %w", rev, cleaned, err)
	}
	return entry.Hash.String(), nil
}

// DiscoverVersionsAt lists <semver>/r<N> directories under subpath in revision.
func DiscoverVersionsAt(ctx context.Context, repoDir string, revision string, subpath string) ([]Version, error) {
	return cacheOp(ctx, repoDir, false, func(c *Cache) ([]Version, error) { return c.DiscoverVersionsAt(ctx, revision, subpath) })
}

// DiscoverVersionsAt is the Cache method form of DiscoverVersionsAt.
func (c *Cache) DiscoverVersionsAt(ctx context.Context, revision string, subpath string) ([]Version, error) {
	tree, err := treeAt(c.repo, revision)
	if err != nil {
		return nil, fmt.Errorf("listing versions at %s (%s): %w", revision, subpath, err)
	}
	prefix := strings.Trim(filepath.ToSlash(subpath), "/")
	root := tree
	if prefix != "" {
		sub, subErr := tree.Tree(prefix)
		if subErr != nil {
			return nil, nil //nolint:nilerr // a missing subtree has no versions
		}
		root = sub
	}

	var all []string
	walkTree(root, "", &all)

	var versions []Version
	for _, p := range all {
		if strings.Count(p, "/") != 1 {
			continue
		}
		ver, parseErr := ParseVersion(p)
		if parseErr != nil || ver.Revision < 1 {
			continue
		}
		versions = append(versions, ver)
	}

	slices.SortFunc(versions, CompareVersion)
	return versions, nil
}

// ChangedPaths lists repo-relative paths differing between base (e.g.
// "refs/remotes/origin/main" or "HEAD") and the working tree, including
// committed, uncommitted, and untracked paths, optionally restricted to the
// under prefixes.
func (c *Cache) ChangedPaths(ctx context.Context, base string, under ...string) ([]string, error) {
	return DiffPathsVsBase(ctx, c.Dir, base, under...)
}

// repoLock guards the git state of one cache repo: exclusive for a writer, shared for a reader.
func repoLock(ctx context.Context, repoDir string, exclusive bool) (*lock.Lock, error) {
	if exclusive {
		return lock.Exclusive(ctx, repoDir+".lock")
	}

	return lock.Shared(ctx, repoDir+".lock")
}

// cacheOp opens a Cache at dir and runs fn, holding the repo lock across both.
func cacheOp[T any](ctx context.Context, dir string, exclusive bool, fn func(*Cache) (T, error)) (T, error) {
	var zero T

	l, err := repoLock(ctx, dir, exclusive)
	if err != nil {
		return zero, err
	}
	defer func() { _ = l.Release() }()

	c, err := OpenCache(dir)
	if err != nil {
		return zero, err
	}

	return fn(c)
}

func cacheOpErr(ctx context.Context, dir string, exclusive bool, fn func(*Cache) error) error {
	_, err := cacheOp(ctx, dir, exclusive, func(c *Cache) (struct{}, error) { return struct{}{}, fn(c) })

	return err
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
