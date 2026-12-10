package git

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	git "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/config"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/utils/merkletrie"
	_ "github.com/go-git/go-git/v6/x/plugin" // registers the default ConfigLoader (env-aware)
	xconfig "github.com/go-git/go-git/v6/x/plugin/config"
	"golang.org/x/crypto/ssh"
)

// ErrNotARepo reports a directory that is not inside a git repository.
var ErrNotARepo = errors.New("not a git repository")

// openRepo opens the git repository at dir (bare repos included) or walks up
// from dir to the containing repository.
func openRepo(dir string) (*git.Repository, error) {
	if repo, err := git.PlainOpen(dir); err == nil {
		return repo, nil
	}
	repo, err := git.PlainOpenWithOptions(dir, &git.PlainOpenOptions{DetectDotGit: true})
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrNotARepo, dir)
	}
	return repo, nil
}

// loadScopedConfig loads a non-local config scope through go-git's default
// ConfigLoader source, which translates GIT_CONFIG_GLOBAL / GIT_CONFIG_SYSTEM
// / GIT_CONFIG_NOSYSTEM the way git itself does.
func loadScopedConfig(scope config.Scope) *config.Config {
	st, err := xconfig.NewAuto().Load(scope)
	if err != nil {
		return config.NewConfig()
	}
	cfg, err := st.Config()
	if err != nil {
		return config.NewConfig()
	}
	return cfg
}

// scopedConfig returns the repository config merged over global and system
// config via the registered ConfigLoader plugin (env-aware).
func scopedConfig(repo *git.Repository) *config.Config {
	cfg, err := repo.ConfigScoped(config.SystemScope)
	if err != nil {
		local, localErr := repo.Config()
		if localErr != nil {
			return config.NewConfig()
		}
		return local
	}
	return cfg
}

// rawRemoteURL reads the un-rewritten remote.<name>.url from the local config.
func rawRemoteURL(repo *git.Repository, name string) string {
	cfg, err := repo.Config()
	if err != nil || cfg.Raw == nil {
		return ""
	}
	return cfg.Raw.Section("remote").Subsection(name).Option("url")
}

// applyInsteadOf rewrites rawURL with url.<base>.insteadOf rules from the
// repository at dir (when openable), plus global and system config.
func applyInsteadOf(dir string, rawURL string) string {
	if rawURL == "" {
		return ""
	}
	var rules []*config.URL
	collect := func(cfg *config.Config) {
		if cfg != nil {
			rules = append(rules, cfg.URLs...)
		}
	}
	if repo, err := openRepo(dir); err == nil {
		collect(scopedConfig(repo))
	} else {
		collect(loadScopedConfig(config.GlobalScope))
		collect(loadScopedConfig(config.SystemScope))
	}
	// Longest matching insteadOf wins, like git.
	best := ""
	for _, u := range rules {
		for _, prefix := range u.InsteadOfs {
			if strings.HasPrefix(rawURL, prefix) && len(prefix) > len(best) {
				best = prefix
			}
		}
	}
	if best != "" {
		for _, u := range rules {
			for _, prefix := range u.InsteadOfs {
				if prefix == best {
					return u.Name + strings.TrimPrefix(rawURL, prefix)
				}
			}
		}
	}
	return rawURL
}

// resolveHash resolves a revision string (sha, branch, tag, rev^{commit}) to a hash.
func resolveHash(repo *git.Repository, rev string) (plumbing.Hash, error) {
	if rev == "" {
		return plumbing.ZeroHash, fmt.Errorf("empty revision")
	}
	h, err := repo.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		h, err = repo.ResolveRevision(plumbing.Revision(rev + "^{commit}"))
		if err != nil {
			return plumbing.ZeroHash, fmt.Errorf("resolving %s: %w", rev, err)
		}
	}
	return *h, nil
}

// commitAt resolves rev to a commit object.
func commitAt(repo *git.Repository, rev string) (*object.Commit, error) {
	h, err := resolveHash(repo, rev)
	if err != nil {
		return nil, err
	}
	c, err := repo.CommitObject(h)
	if err != nil {
		return nil, fmt.Errorf("resolving %s to a commit: %w", rev, err)
	}
	return c, nil
}

// treeAt resolves rev to its root tree.
func treeAt(repo *git.Repository, rev string) (*object.Tree, error) {
	c, err := commitAt(repo, rev)
	if err != nil {
		return nil, err
	}
	return c.Tree()
}

// encodeObject returns the raw bytes of an encoded object.
func encodeObject(obj plumbing.EncodedObject) ([]byte, error) {
	r, err := obj.Reader()
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return io.ReadAll(r)
}

// CatFileCommit returns the raw commit object bytes for rev (git cat-file commit).
func CatFileCommit(ctx context.Context, repoDir string, rev string) ([]byte, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return nil, err
	}
	c, err := commitAt(repo, rev)
	if err != nil {
		return nil, err
	}
	obj, err := repo.Storer.EncodedObject(plumbing.CommitObject, c.Hash)
	if err != nil {
		return nil, err
	}
	return encodeObject(obj)
}

// CatFileBlob returns the blob bytes at rev:path (git cat-file blob rev:path).
func CatFileBlob(ctx context.Context, repoDir string, rev string, path string) ([]byte, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return nil, err
	}
	tree, err := treeAt(repo, rev)
	if err != nil {
		return nil, err
	}
	entry, err := tree.FindEntry(strings.Trim(path, "/"))
	if err != nil {
		return nil, fmt.Errorf("no %s at %s: %w", path, rev, err)
	}
	blob, err := object.GetBlob(repo.Storer, entry.Hash)
	if err != nil {
		return nil, fmt.Errorf("reading %s at %s: %w", path, rev, err)
	}
	r, err := blob.Reader()
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return io.ReadAll(r)
}

// walkTree collects every entry path (files and directories) under prefix in tree.
func walkTree(t *object.Tree, prefix string, out *[]string) {
	for _, e := range t.Entries {
		p := e.Name
		if prefix != "" {
			p = prefix + "/" + e.Name
		}
		*out = append(*out, p)
		if e.Mode == filemode.Dir {
			if sub, err := t.Tree(p); err == nil {
				walkTree(sub, p, out)
			}
		}
	}
}

// ListTreeFiles lists all file paths under dir in rev (git ls-tree -r --name-only rev -- dir).
func ListTreeFiles(ctx context.Context, repoDir string, rev string, dir string) ([]string, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return nil, err
	}
	tree, err := treeAt(repo, rev)
	if err != nil {
		return nil, err
	}
	prefix := strings.Trim(dir, "/")
	root := tree
	if prefix != "" {
		sub, subErr := tree.Tree(prefix)
		if subErr != nil {
			return nil, nil //nolint:nilerr // a missing subtree simply has no files
		}
		root = sub
	}
	var out []string
	err = root.Files().ForEach(func(f *object.File) error {
		name := f.Name
		if prefix != "" {
			name = prefix + "/" + name
		}
		out = append(out, name)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// ListTreeDirs lists the direct child directory names under prefix in rev
// (git ls-tree -d --name-only rev prefix/).
func ListTreeDirs(ctx context.Context, repoDir string, rev string, prefix string) ([]string, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return nil, err
	}
	tree, err := treeAt(repo, rev)
	if err != nil {
		return nil, err
	}
	p := strings.Trim(prefix, "/")
	root := tree
	if p != "" {
		sub, subErr := tree.Tree(p)
		if subErr != nil {
			return nil, nil //nolint:nilerr // a missing subtree simply has no dirs
		}
		root = sub
	}
	var out []string
	for _, e := range root.Entries {
		if e.Mode == filemode.Dir {
			out = append(out, e.Name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// RevListOptions controls RevList.
type RevListOptions struct {
	// From is the start revision (sha, branch, or HEAD). Required unless All.
	From string
	// Range is an "old..new" range; commits reachable from new but not old.
	Range string
	// All lists commits reachable from every ref (git rev-list --all).
	All bool
	// FirstParent follows only the first parent.
	FirstParent bool
	// Reverse returns oldest-first.
	Reverse bool
	// Path filters to commits touching path (a file or directory prefix).
	Path string
}

// RevList lists commit SHAs like git rev-list.
func RevList(ctx context.Context, repoDir string, opts RevListOptions) ([]string, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return nil, err
	}

	pathFilter := func(p string) bool { return true }
	if opts.Path != "" {
		prefix := strings.Trim(opts.Path, "/") + "/"
		pathFilter = func(p string) bool {
			return p == strings.Trim(opts.Path, "/") || strings.HasPrefix(p, prefix)
		}
	}

	// First-parent walks are done manually (go-git Log has no first-parent mode).
	if opts.FirstParent {
		var start, stop plumbing.Hash
		if opts.Range != "" {
			oldRev, newRev, _ := strings.Cut(opts.Range, "..")
			h, err := resolveHash(repo, newRev)
			if err != nil {
				return nil, err
			}
			start = h
			h, err = resolveHash(repo, oldRev)
			if err != nil {
				return nil, err
			}
			stop = h
		} else {
			h, err := resolveHash(repo, opts.From)
			if err != nil {
				return nil, err
			}
			start = h
		}
		var out []string
		cur := start
		for {
			c, err := repo.CommitObject(cur)
			if err != nil {
				return nil, fmt.Errorf("walking %s: %w", cur, err)
			}
			if opts.Range != "" && cur == stop {
				break
			}
			if opts.Path == "" {
				out = append(out, cur.String())
			} else {
				touches, err := commitTouchesPath(c, opts.Path)
				if err != nil {
					return nil, err
				}
				if touches {
					out = append(out, cur.String())
				}
			}
			if c.NumParents() == 0 {
				break
			}
			parent, err := c.Parents().Next()
			if err != nil {
				return nil, err
			}
			cur = parent.Hash
		}
		if opts.Reverse {
			slicesReverse(out)
		}
		return out, nil
	}

	if opts.All {
		out, err := revListAll(repo, pathFilter, opts.Reverse)
		if err != nil {
			return nil, err
		}
		return out, nil
	}

	from := opts.From
	if opts.Range != "" {
		_, newRev, _ := strings.Cut(opts.Range, "..")
		if from == "" {
			from = newRev
		}
	}
	h, err := resolveHash(repo, from)
	if err != nil {
		return nil, err
	}
	logOpts := &git.LogOptions{From: h, PathFilter: pathFilter}
	if opts.Range != "" {
		oldRev, _, _ := strings.Cut(opts.Range, "..")
		to, err := resolveHash(repo, oldRev)
		if err != nil {
			return nil, err
		}
		logOpts.To = to
	}
	iter, err := repo.Log(logOpts)
	if err != nil {
		return nil, fmt.Errorf("walking history: %w", err)
	}
	var out []string
	err = iter.ForEach(func(c *object.Commit) error {
		out = append(out, c.Hash.String())
		return nil
	})
	if err != nil {
		return nil, err
	}
	if opts.Reverse {
		slicesReverse(out)
	}
	return out, nil
}

// revListAll collects every commit reachable from any ref and returns them in
// topological order (git rev-list --all --topo-order); when reverse is set,
// parents come before children (--reverse).
func revListAll(repo *git.Repository, pathFilter func(string) bool, reverse bool) ([]string, error) {
	iter, err := repo.Log(&git.LogOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("walking all refs: %w", err)
	}
	byHash := map[plumbing.Hash]*object.Commit{}
	var order []plumbing.Hash
	err = iter.ForEach(func(c *object.Commit) error {
		if _, ok := byHash[c.Hash]; !ok {
			byHash[c.Hash] = c
			order = append(order, c.Hash)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Kahn's algorithm for parents-before-children ordering.
	children := map[plumbing.Hash][]plumbing.Hash{}
	indegree := map[plumbing.Hash]int{}
	for _, h := range order {
		c := byHash[h]
		parents := 0
		_ = c.Parents().ForEach(func(p *object.Commit) error {
			if _, ok := byHash[p.Hash]; ok {
				children[p.Hash] = append(children[p.Hash], h)
				parents++
			}
			return nil
		})
		indegree[h] = parents
	}
	var queue []plumbing.Hash
	for _, h := range order {
		if indegree[h] == 0 {
			queue = append(queue, h)
		}
	}
	var sorted []plumbing.Hash
	for len(queue) > 0 {
		h := queue[0]
		queue = queue[1:]
		sorted = append(sorted, h)
		for _, child := range children[h] {
			indegree[child]--
			if indegree[child] == 0 {
				queue = append(queue, child)
			}
		}
	}

	var out []string
	for _, h := range sorted {
		c := byHash[h]
		if optsPathMatch(pathFilter, c) {
			out = append(out, h.String())
		}
	}
	if !reverse {
		slicesReverse(out)
	}
	return out, nil
}

// opts_pathMatch reports whether commit c passes the path filter (vs first parent).
func optsPathMatch(pathFilter func(string) bool, c *object.Commit) bool {
	if pathFilter == nil {
		return true
	}
	// The filter is a path predicate; apply it to the files the commit changed.
	if c.NumParents() == 0 {
		tree, err := c.Tree()
		if err != nil {
			return false
		}
		found := false
		_ = tree.Files().ForEach(func(f *object.File) error {
			if pathFilter(f.Name) {
				found = true
			}
			return nil
		})
		return found
	}
	parent, err := c.Parents().Next()
	if err != nil {
		return false
	}
	oldTree, err := parent.Tree()
	if err != nil {
		return false
	}
	newTree, err := c.Tree()
	if err != nil {
		return false
	}
	changes, err := object.DiffTree(oldTree, newTree)
	if err != nil {
		return false
	}
	for _, ch := range changes {
		if pathFilter(ch.From.Name) || pathFilter(ch.To.Name) {
			return true
		}
	}
	return false
}

func slicesReverse(s []string) {
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
}

// commitTouchesPath reports whether commit c changed path relative to its first parent.
func commitTouchesPath(c *object.Commit, path string) (bool, error) {
	if c.NumParents() == 0 {
		// Root commit: touches when path exists in its tree.
		tree, err := c.Tree()
		if err != nil {
			return false, err
		}
		_, err = tree.FindEntry(strings.Trim(path, "/"))
		return err == nil, nil
	}
	parent, err := c.Parents().Next()
	if err != nil {
		return false, err
	}
	oldTree, err := parent.Tree()
	if err != nil {
		return false, err
	}
	newTree, err := c.Tree()
	if err != nil {
		return false, err
	}
	changes, err := object.DiffTree(oldTree, newTree)
	if err != nil {
		return false, err
	}
	prefix := strings.Trim(path, "/")
	for _, ch := range changes {
		from := ch.From.Name
		to := ch.To.Name
		if (from != "" && (from == prefix || strings.HasPrefix(from, prefix+"/"))) ||
			(to != "" && (to == prefix || strings.HasPrefix(to, prefix+"/"))) {
			return true, nil
		}
	}
	return false, nil
}

// ListAllRefs lists refnames under refs/heads, refs/remotes, and refs/tags,
// excluding symbolic refs like refs/remotes/origin/HEAD.
func ListAllRefs(ctx context.Context, repoDir string) ([]string, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return nil, err
	}
	iter, err := repo.References()
	if err != nil {
		return nil, err
	}
	var out []string
	err = iter.ForEach(func(ref *plumbing.Reference) error {
		name := string(ref.Name())
		if ref.Type() == plumbing.SymbolicReference {
			return nil
		}
		if strings.HasPrefix(name, "refs/heads/") || strings.HasPrefix(name, "refs/remotes/") || strings.HasPrefix(name, "refs/tags/") {
			out = append(out, name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// IsAncestor reports whether oldRev is an ancestor of newRev (git merge-base --is-ancestor).
func IsAncestor(ctx context.Context, repoDir string, oldRev string, newRev string) (bool, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return false, err
	}
	oldC, err := commitAt(repo, oldRev)
	if err != nil {
		return false, err
	}
	newC, err := commitAt(repo, newRev)
	if err != nil {
		return false, err
	}
	bases, err := oldC.MergeBase(newC)
	if err != nil {
		return false, err
	}
	for _, b := range bases {
		if b.Hash == oldC.Hash {
			return true, nil
		}
	}
	return false, nil
}

// DiffTreeRoot lists the files changed by commit sha, including the root commit
// (git diff-tree --no-commit-id --name-only -r --root sha).
func DiffTreeRoot(ctx context.Context, repoDir string, sha string) ([]string, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return nil, err
	}
	c, err := commitAt(repo, sha)
	if err != nil {
		return nil, err
	}
	var oldTree *object.Tree
	if c.NumParents() > 0 {
		parent, err := c.Parents().Next()
		if err != nil {
			return nil, err
		}
		oldTree, err = parent.Tree()
		if err != nil {
			return nil, err
		}
	}
	newTree, err := c.Tree()
	if err != nil {
		return nil, err
	}
	changes, err := object.DiffTree(oldTree, newTree)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ch := range changes {
		name := ch.To.Name
		if name == "" {
			name = ch.From.Name
		}
		if name != "" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// DiffEntry is one name-status diff entry (status letter + repo-relative path).
type DiffEntry struct {
	Status string
	Path   string
}

// DiffNameStatus lists changes between two commits as name-status entries
// (git diff --name-status --no-renames -z a b -- paths...).
func DiffNameStatus(ctx context.Context, repoDir string, a string, b string, paths ...string) ([]DiffEntry, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return nil, err
	}
	treeA, err := treeAt(repo, a)
	if err != nil {
		return nil, err
	}
	treeB, err := treeAt(repo, b)
	if err != nil {
		return nil, err
	}
	changes, err := object.DiffTree(treeA, treeB)
	if err != nil {
		return nil, err
	}
	var out []DiffEntry
	for _, ch := range changes {
		name := ch.To.Name
		if name == "" {
			name = ch.From.Name
		}
		if name == "" || !pathUnder(name, paths) {
			continue
		}
		out = append(out, DiffEntry{Status: changeStatus(ch), Path: name})
	}
	return out, nil
}

func changeStatus(ch *object.Change) string {
	action, err := ch.Action()
	if err != nil {
		return "M"
	}
	switch action {
	case merkletrie.Insert:
		return "A"
	case merkletrie.Delete:
		return "D"
	default:
		return "M"
	}
}

func pathUnder(p string, paths []string) bool {
	if len(paths) == 0 {
		return true
	}
	for _, prefix := range paths {
		prefix = strings.Trim(prefix, "/")
		if prefix == "" || p == prefix || strings.HasPrefix(p, prefix+"/") {
			return true
		}
	}
	return false
}

// DiffPathsVsBase returns the sorted union of paths changed between base and
// HEAD, between base and the working tree/index, and untracked paths,
// optionally restricted to the under prefixes (git diff base...HEAD, git diff
// base, git ls-files --others --exclude-standard).
func DiffPathsVsBase(ctx context.Context, repoDir string, base string, under ...string) ([]string, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return nil, err
	}
	w, err := repo.Worktree()
	if err != nil {
		return nil, err
	}

	set := map[string]struct{}{}

	baseC, err := commitAt(repo, base)
	if err != nil {
		return nil, err
	}
	headRef, err := repo.Head()
	if err != nil {
		return nil, err
	}
	headC, err := repo.CommitObject(headRef.Hash())
	if err != nil {
		return nil, err
	}

	// Committed changes base...HEAD (merge-base..HEAD).
	bases, err := baseC.MergeBase(headC)
	if err != nil {
		return nil, err
	}
	committedBase := baseC
	if len(bases) > 0 {
		committedBase = bases[0]
	}
	committed, err := object.DiffTree(mustTree(committedBase), mustTree(headC))
	if err != nil {
		return nil, err
	}
	for _, ch := range committed {
		name := ch.To.Name
		if name == "" {
			name = ch.From.Name
		}
		if name != "" {
			set[name] = struct{}{}
		}
	}

	// Uncommitted (index/worktree vs HEAD) and untracked.
	status, err := w.Status()
	if err != nil {
		return nil, err
	}
	for p, fs := range status {
		if fs.Staging == git.Untracked && fs.Worktree == git.Untracked {
			set[p] = struct{}{}
			continue
		}
		if fs.Staging != git.Unmodified || fs.Worktree != git.Unmodified {
			set[p] = struct{}{}
		}
	}

	var out []string
	for p := range set {
		if pathUnder(p, under) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

func mustTree(c *object.Commit) *object.Tree {
	t, err := c.Tree()
	if err != nil {
		panic(err)
	}
	return t
}

// IndexDiffersFromHead reports whether the index has staged changes relative to
// HEAD (inverse of git diff --cached --quiet succeeding).
func IndexDiffersFromHead(ctx context.Context, repoDir string) (bool, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return false, err
	}
	w, err := repo.Worktree()
	if err != nil {
		return false, err
	}
	status, err := w.Status()
	if err != nil {
		return false, err
	}
	for _, fs := range status {
		if fs.Staging != git.Unmodified && fs.Staging != git.Untracked {
			return true, nil
		}
	}
	return false, nil
}

// RemoteURLRaw returns the configured (un-rewritten) URL of remote in repoDir,
// or "" when unset (git config --get remote.<name>.url).
func RemoteURLRaw(ctx context.Context, repoDir string, remote string) string {
	repo, err := openRepo(repoDir)
	if err != nil {
		return ""
	}
	return rawRemoteURL(repo, remote)
}

// TransportURL resolves remote's raw URL through url.insteadOf rules from the
// repo at repoDir plus global/system config (the URL git would actually use).
func TransportURL(ctx context.Context, repoDir string, remote string) string {
	raw := RemoteURLRaw(ctx, repoDir, remote)
	return applyInsteadOf(repoDir, raw)
}

// RefExists reports whether ref resolves in repoDir (git rev-parse --verify ref).
func RefExists(ctx context.Context, repoDir string, ref string) bool {
	repo, err := openRepo(repoDir)
	if err != nil {
		return false
	}
	_, err = repo.Reference(plumbing.ReferenceName(ref), true)
	return err == nil
}

// ResolveRev resolves rev to its full SHA (git rev-parse rev).
func ResolveRev(ctx context.Context, repoDir string, rev string) (string, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return "", err
	}
	h, err := resolveHash(repo, rev)
	if err != nil {
		return "", err
	}
	return h.String(), nil
}

// FetchRemote fetches from remote in repoDir (git fetch --no-tags remote [ref]).
// An empty ref fetches the remote's configured refspecs; otherwise the single
// ref is fetched on top.
func FetchRemote(ctx context.Context, repoDir string, remote string, withTags bool, ref string) error {
	repo, err := openRepo(repoDir)
	if err != nil {
		return err
	}
	opts := &git.FetchOptions{RemoteName: remote, Tags: plumbing.NoTags}
	if withTags {
		opts.Tags = plumbing.AllTags
	}
	if ref != "" {
		opts.RefSpecs = []config.RefSpec{
			config.RefSpec("+refs/heads/*:refs/remotes/" + remote + "/*"),
			config.RefSpec("+refs/heads/" + ref + ":refs/remotes/" + remote + "/" + ref),
		}
	}
	err = repo.FetchContext(ctx, opts)
	if errors.Is(err, git.NoErrAlreadyUpToDate) {
		return nil
	}
	return err
}

// FetchRef fetches a single arbitrary ref (e.g. refs/pull/N/head) over the
// given transport URL into a local ref of the same name and returns its SHA
// (git fetch remote refs/pull/N/head + git rev-parse FETCH_HEAD).
func FetchRef(ctx context.Context, repoDir string, transportURL string, ref string) (string, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return "", err
	}
	err = repo.FetchContext(ctx, &git.FetchOptions{
		RemoteName: "origin",
		RemoteURL:  transportURL,
		Tags:       plumbing.NoTags,
		RefSpecs:   []config.RefSpec{config.RefSpec("+" + ref + ":" + ref)},
	})
	if err != nil {
		return "", err
	}
	return ResolveRev(ctx, repoDir, ref)
}

// RewriteURL applies url.insteadOf rules from the repo at configDir (when
// openable) plus global/system config to rawURL, returning the transport URL.
func RewriteURL(ctx context.Context, configDir string, rawURL string) string {
	return applyInsteadOf(configDir, rawURL)
}

// Clone clones a transport-ready url into dir (git clone --no-tags url dir).
// Callers resolve url.insteadOf rewrites with RewriteURL first.
func Clone(ctx context.Context, url string, dir string, withTags bool) error {
	opts := &git.CloneOptions{URL: url, Tags: plumbing.NoTags}
	if withTags {
		opts.Tags = plumbing.AllTags
	}
	_, err := git.PlainCloneContext(ctx, dir, opts)
	return err
}

// CloneLocal clones the local repository at srcDir into dstDir (all refs, so
// remote-tracking refs and their objects come along) and copies the user/gpg
// config so signed commits work in the clone (stands in for git worktree add,
// which shares the source's config and refs).
func CloneLocal(ctx context.Context, srcDir string, dstDir string) error {
	src, err := openRepo(srcDir)
	if err != nil {
		return err
	}
	dst, err := git.PlainInit(dstDir, false)
	if err != nil {
		return fmt.Errorf("initializing %s: %w", dstDir, err)
	}
	allRefs := config.RefSpec("+refs/*:refs/*")
	remote, err := dst.CreateRemote(&config.RemoteConfig{
		Name:  "origin",
		URLs:  []string{srcDir},
		Fetch: []config.RefSpec{allRefs},
	})
	if err != nil {
		return err
	}
	err = remote.FetchContext(ctx, &git.FetchOptions{RefSpecs: []config.RefSpec{allRefs}, Tags: plumbing.AllTags})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return fmt.Errorf("cloning %s: %w", srcDir, err)
	}
	// Point the clone's HEAD at the source's HEAD.
	if srcHead, headErr := src.Head(); headErr == nil {
		_ = dst.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, srcHead.Hash()))
	}

	srcCfg, err := src.Config()
	if err != nil {
		return err
	}
	dstCfg, err := dst.Config()
	if err != nil {
		return err
	}
	dstCfg.User = srcCfg.User
	dstCfg.GPG = srcCfg.GPG
	dstCfg.Author = srcCfg.Author
	dstCfg.Committer = srcCfg.Committer
	if err := dst.SetConfig(dstCfg); err != nil {
		return fmt.Errorf("copying git identity config: %w", err)
	}
	return nil
}

// StagePaths stages the given repo-relative paths (git add -- paths...).
func StagePaths(ctx context.Context, repoDir string, paths ...string) error {
	repo, err := openRepo(repoDir)
	if err != nil {
		return err
	}
	w, err := repo.Worktree()
	if err != nil {
		return err
	}
	for _, p := range paths {
		if _, err := w.Add(strings.Trim(p, "/")); err != nil {
			return fmt.Errorf("staging %s: %w", p, err)
		}
	}
	return nil
}

// StageAll stages every change in the worktree (git add -A -- .).
func StageAll(ctx context.Context, repoDir string) error {
	repo, err := openRepo(repoDir)
	if err != nil {
		return err
	}
	w, err := repo.Worktree()
	if err != nil {
		return err
	}
	return w.AddWithOptions(&git.AddOptions{All: true})
}

// sshSigner implements git.Signer producing a git-compatible SSHSIG armored
// signature (what git commit -S produces with gpg.format=ssh).
type sshSigner struct {
	signer ssh.Signer
}

type sshSigBlob struct {
	Version       uint32
	PublicKey     []byte
	Namespace     string
	Reserved      string
	HashAlgorithm string
	Signature     []byte
}

type sshSigSignedData struct {
	Namespace     string
	Reserved      string
	HashAlgorithm string
	Hash          []byte
}

func (s *sshSigner) Sign(_ context.Context, message io.Reader) ([]byte, error) {
	payload, err := io.ReadAll(message)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(payload)
	signed := append([]byte("SSHSIG"), ssh.Marshal(sshSigSignedData{
		Namespace:     "git",
		HashAlgorithm: "sha256",
		Hash:          digest[:],
	})...)
	sig, err := s.signer.Sign(nil, signed)
	if err != nil {
		return nil, fmt.Errorf("signing commit: %w", err)
	}
	blob := append([]byte("SSHSIG"), ssh.Marshal(sshSigBlob{
		Version:       1,
		PublicKey:     s.signer.PublicKey().Marshal(),
		Namespace:     "git",
		HashAlgorithm: "sha256",
		Signature:     ssh.Marshal(sig),
	})...)

	var b64 strings.Builder
	enc := base64.StdEncoding.EncodeToString(blob)
	for i := 0; i < len(enc); i += 64 {
		end := i + 64
		if end > len(enc) {
			end = len(enc)
		}
		b64.WriteString(enc[i:end])
		b64.WriteByte('\n')
	}
	return []byte("-----BEGIN SSH SIGNATURE-----\n" + b64.String() + "-----END SSH SIGNATURE-----\n"), nil
}

// loadSSHSigner reads user.signingkey from the merged config of repoDir and
// returns an SSH signer for the private key file.
func loadSSHSigner(repoDir string) (*sshSigner, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return nil, err
	}
	cfg := scopedConfig(repo)
	key := strings.TrimSpace(cfg.User.SigningKey)
	if key == "" {
		return nil, fmt.Errorf("git user.signingkey is not configured")
	}
	if strings.HasPrefix(key, "~/") {
		home, err := os.UserHomeDir()
		if err == nil {
			key = filepath.Join(home, key[2:])
		}
	}
	data, err := os.ReadFile(key)
	if err != nil {
		return nil, fmt.Errorf("reading signing key %s: %w", key, err)
	}
	signer, err := ssh.ParsePrivateKey(data)
	if err != nil {
		return nil, fmt.Errorf("parsing signing key %s: %w", key, err)
	}
	return &sshSigner{signer: signer}, nil
}

// CommitSigned creates an SSH-signed commit on HEAD with the staged index
// (git commit -S -m msg). Returns the new commit SHA.
func CommitSigned(ctx context.Context, repoDir string, msg string) (string, error) {
	return CommitSignedParents(ctx, repoDir, msg, nil)
}

// CommitSignedParents is CommitSigned with explicit parent hashes (used for
// merge commits with two parents).
func CommitSignedParents(ctx context.Context, repoDir string, msg string, parents []string) (string, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return "", err
	}
	w, err := repo.Worktree()
	if err != nil {
		return "", err
	}
	signer, err := loadSSHSigner(repoDir)
	if err != nil {
		return "", err
	}
	cfg := scopedConfig(repo)
	name := cfg.User.Name
	email := cfg.User.Email
	if name == "" || email == "" {
		return "", fmt.Errorf("git user.name and user.email are required to commit")
	}
	sig := &object.Signature{Name: name, Email: email}
	var parentHashes []plumbing.Hash
	for _, p := range parents {
		h, err := resolveHash(repo, p)
		if err != nil {
			return "", err
		}
		parentHashes = append(parentHashes, h)
	}
	h, err := w.Commit(msg, &git.CommitOptions{
		Author:    sig,
		Committer: sig,
		Signer:    signer,
		Parents:   parentHashes,
	})
	if err != nil {
		return "", fmt.Errorf("creating signed commit: %w", err)
	}
	return h.String(), nil
}

// SetHeadDetached points HEAD at hash without touching index or worktree.
func SetHeadDetached(ctx context.Context, repoDir string, hash string) error {
	repo, err := openRepo(repoDir)
	if err != nil {
		return err
	}
	h, err := resolveHash(repo, hash)
	if err != nil {
		return err
	}
	return repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, h))
}

// ResetHardTo detaches HEAD at rev and resets index and worktree to it
// (git checkout --detach --force / merge --ff-only equivalent).
func ResetHardTo(ctx context.Context, repoDir string, rev string) error {
	repo, err := openRepo(repoDir)
	if err != nil {
		return err
	}
	h, err := resolveHash(repo, rev)
	if err != nil {
		return err
	}
	err = repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, h))
	if err != nil {
		return err
	}
	w, err := repo.Worktree()
	if err != nil {
		return err
	}
	return w.Reset(&git.ResetOptions{Mode: git.HardReset})
}

// StageTreeAsIndex resets the index to rev's tree while leaving HEAD and the
// worktree alone (the staging half of git merge --squash / --no-ff --no-commit).
func StageTreeAsIndex(ctx context.Context, repoDir string, rev string) error {
	repo, err := openRepo(repoDir)
	if err != nil {
		return err
	}
	head, err := repo.Head()
	if err != nil {
		return err
	}
	w, err := repo.Worktree()
	if err != nil {
		return err
	}
	h, err := resolveHash(repo, rev)
	if err != nil {
		return err
	}
	// HardReset moves index, worktree, and HEAD to rev; move HEAD back so the
	// next commit lands on the original base with the merged tree staged.
	err = w.Reset(&git.ResetOptions{Commit: h, Mode: git.HardReset})
	if err != nil {
		return err
	}
	return repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, head.Hash()))
}

// PushRef pushes a local ref to a remote branch over the given transport URL.
// forceWithLease performs a manual lease: the remote ref is read first and the
// push is rejected unless it still matches (git push --force-with-lease).
func PushRef(ctx context.Context, repoDir string, transportURL string, localRef string, remoteBranch string, forceWithLease bool) error {
	repo, err := openRepo(repoDir)
	if err != nil {
		return err
	}
	remote := git.NewRemote(repo.Storer, &config.RemoteConfig{Name: "origin", URLs: []string{transportURL}})
	refSpec := config.RefSpec(localRef + ":refs/heads/" + remoteBranch)
	opts := &git.PushOptions{RefSpecs: []config.RefSpec{refSpec}}
	if forceWithLease {
		opts.Force = true
		refs, listErr := remote.ListContext(ctx, &git.ListOptions{})
		if listErr != nil {
			return fmt.Errorf("reading remote refs for lease: %w", listErr)
		}
		// Lease only when the remote ref exists; a non-existent ref needs a
		// plain force push (git --force-with-lease semantics).
		leaseRef := plumbing.ReferenceName("refs/heads/" + remoteBranch)
		for _, r := range refs {
			if r.Name() == leaseRef {
				opts.ForceWithLease = &git.ForceWithLease{RefName: leaseRef, Hash: r.Hash()}
			}
		}
	}
	err = remote.PushContext(ctx, opts)
	if errors.Is(err, git.NoErrAlreadyUpToDate) {
		return nil
	}
	return err
}

// CommitAuthor returns the author name and email of rev (git log -1 --format=%an%n%ae).
func CommitAuthor(ctx context.Context, repoDir string, rev string) (string, string, error) {
	repo, err := openRepo(repoDir)
	if err != nil {
		return "", "", err
	}
	c, err := commitAt(repo, rev)
	if err != nil {
		return "", "", err
	}
	return c.Author.Name, c.Author.Email, nil
}

// ShowToplevel returns the absolute git root of the repository containing dir.
func showToplevel(dir string) (string, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return "", err
	}
	w, err := repo.Worktree()
	if err != nil {
		return "", fmt.Errorf("%w: %s is bare", ErrNotARepo, dir)
	}
	return w.Filesystem().Root(), nil
}

// ConfigValue returns a git config value for dir ("" when unset), reading the
// repo config merged over global and system config (git config --get key).
func configValue(dir string, key string) string {
	var repo *git.Repository
	if dir != "" {
		repo, _ = openRepo(dir)
	}
	var cfg *config.Config
	if repo != nil {
		cfg = scopedConfig(repo)
	} else {
		merged := config.Merge(config.NewConfig(), loadScopedConfig(config.SystemScope), loadScopedConfig(config.GlobalScope))
		cfg = &merged
	}
	switch key {
	case "user.name":
		return cfg.User.Name
	case "user.email":
		return cfg.User.Email
	case "user.signingkey":
		return cfg.User.SigningKey
	case "gpg.format":
		return cfg.GPG.Format
	}
	if strings.HasPrefix(key, "remote.") && strings.HasSuffix(key, ".url") {
		name := strings.TrimSuffix(strings.TrimPrefix(key, "remote."), ".url")
		if repo != nil {
			return rawRemoteURL(repo, name)
		}
	}
	return ""
}

// defaultBranchOf returns the remote HEAD branch name of remote in repoDir,
// falling back to the local HEAD branch, then "main" (git symbolic-ref
// refs/remotes/<remote>/HEAD).
func defaultBranchOf(repoDir string, remote string) string {
	repo, err := openRepo(repoDir)
	if err != nil {
		return "main"
	}
	ref, err := repo.Reference(plumbing.ReferenceName("refs/remotes/"+remote+"/HEAD"), false)
	if err == nil && ref.Type() == plumbing.SymbolicReference {
		target := string(ref.Target())
		if b, ok := strings.CutPrefix(target, "refs/remotes/"+remote+"/"); ok && b != "" {
			return b
		}
	}
	if head, err := repo.Head(); err == nil && head.Name().IsBranch() {
		return head.Name().Short()
	}
	return "main"
}
