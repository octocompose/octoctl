package publish

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/trust"
)

// ErrImmutabilityViolation reports a merge that modifies already-released files.
var ErrImmutabilityViolation = errors.New("immutability violation")

// MergeOptions carries what the chart merge command reads.
type MergeOptions struct {
	PRArg     string
	Repo      string
	Remote    string
	RemoteSet bool
	Base      string
	Strategy  string
	Message   string
	DryRun    bool
	Yes       bool
}

type diffEntry struct {
	status string
	path   string
}

type signerChange struct {
	status      string
	path        string
	fingerprint string
}

// Merge fetches a chart PR, validates immutability and CUE charts, signs the
// merge locally, and pushes it to the base branch.
func Merge(ctx context.Context, eng *octo.Engine, opts MergeOptions) error {
	strategy := strings.ToLower(strings.TrimSpace(opts.Strategy))
	if strategy == "" {
		strategy = "squash"
	}
	if strategy != "squash" && strategy != "merge" && strategy != "ff" {
		return fmt.Errorf("invalid --strategy %q (expected squash, merge, or ff)", opts.Strategy)
	}

	prID, repo, err := ParsePRArg(opts.PRArg, opts.Repo)
	if err != nil {
		return err
	}
	if repo != "" && opts.RemoteSet {
		return fmt.Errorf("--remote cannot be used with --repo or a pull request URL")
	}

	var localRoot string
	remote := strings.TrimSpace(opts.Remote)
	if remote == "" {
		remote = "origin"
	}

	var host string
	var ownerRepo string
	var cloneURL string
	var forgeURL string

	if repo != "" {
		remote = "origin"
		globalCfg, cfgErr := config.LoadGlobal(eng.GlobalConfigPath)
		if cfgErr != nil {
			return cfgErr
		}
		host, ownerRepo = extractHostAndOwnerRepo(repo)
		rewritten := config.RewriteRepo(repo, globalCfg.Repos.Rewrite)
		if rewritten != repo {
			cloneURL = git.ResolveCloneURL(repo, globalCfg.Repos.Rewrite)
		} else if host != "" && ownerRepo != "" {
			cloneURL = fmt.Sprintf("git@%s:%s.git", host, ownerRepo)
		} else {
			cloneURL = git.ResolveCloneURL(repo, nil)
		}
		forgeURL = cloneURL
	} else {
		localRoot = git.FindChartRepoRoot(eng.Cwd)
		if localRoot == "" {
			return fmt.Errorf("no cue.mod/module.cue found above %s (pass --repo <host>/<owner>/<repo> to merge outside a local checkout)", eng.Cwd)
		}
		if _, err := git.ShowToplevel(ctx, localRoot); err != nil {
			return fmt.Errorf("%s is not a Git repository", localRoot)
		}

		// Raw configured URL: the transport URL would apply url.insteadOf
		// rewrites meant for transport, not for forge resolution.
		forgeURL = git.RemoteURLRaw(ctx, localRoot, remote)
		if forgeURL == "" {
			return fmt.Errorf("resolving remote %s: no URL configured", remote)
		}
		_, ownerRepo = git.ParseRepoFromURL(forgeURL)
		if ownerRepo == "" {
			_, ownerRepo = extractHostAndOwnerRepo(render.ReadCueModulePath(localRoot))
		}
	}

	// Step 1: optional forge metadata check before cloning or creating a
	// worktree. Remotes without a detectable forge skip it (zero metadata).
	var prMeta git.PRInfo
	if ownerRepo != "" && forgeURL != "" && !strings.HasPrefix(forgeURL, "file://") {
		target, resolveErr := git.ResolveForge(ctx, forgeURL, git.ForgeOpts{RequireAuth: false})
		if resolveErr == nil {
			meta, metaErr := target.GetPR(ctx, prID)
			if metaErr != nil {
				return fmt.Errorf("fetching PR #%d metadata: %w", prID, metaErr)
			}
			prMeta = *meta
		}
	}
	if prMeta.Merged {
		return fmt.Errorf("PR #%d is already merged", prID)
	}
	if prMeta.State != "" && prMeta.State != "open" {
		return fmt.Errorf("PR #%d is %s (expected open)", prID, prMeta.State)
	}
	if prMeta.Draft {
		return fmt.Errorf("PR #%d is a draft", prID)
	}

	// Step 2: prepare isolated workspace (temp clone or temp detached worktree).
	var workDir string
	var baseBranch string
	if repo != "" {
		tmpDir, tmpErr := os.MkdirTemp("", "octoctl-merge-*")
		if tmpErr != nil {
			return fmt.Errorf("creating temp clone dir: %w", tmpErr)
		}
		defer func() { _ = os.RemoveAll(tmpDir) }()

		err = git.Clone(ctx, git.RewriteURL(ctx, eng.Cwd, cloneURL), tmpDir, false)
		if err != nil {
			return fmt.Errorf("cloning %s: %w", cloneURL, err)
		}
		workDir = tmpDir

		baseBranch = git.ResolveMergeBaseBranch(ctx, workDir, remote, opts.Base, prMeta.BaseRef)
		remoteRef := fmt.Sprintf("refs/remotes/%s/%s", remote, baseBranch)
		if !git.RefExists(ctx, workDir, remoteRef) {
			return fmt.Errorf("base branch %q not found on %s", baseBranch, repo)
		}
		err = git.ResetHardTo(ctx, workDir, remoteRef)
		if err != nil {
			return fmt.Errorf("checking out %s: %w", remoteRef, err)
		}
	} else {
		err = git.FetchRemote(ctx, localRoot, remote, false, "")
		if err != nil {
			return fmt.Errorf("fetching remote %s: %w", remote, err)
		}

		baseBranch = git.ResolveMergeBaseBranch(ctx, localRoot, remote, opts.Base, prMeta.BaseRef)
		remoteRef := fmt.Sprintf("refs/remotes/%s/%s", remote, baseBranch)
		if !git.RefExists(ctx, localRoot, remoteRef) {
			return fmt.Errorf("base branch %q not found on %s", baseBranch, remote)
		}

		tmpParent, tmpErr := os.MkdirTemp("", "octoctl-merge-*")
		if tmpErr != nil {
			return fmt.Errorf("creating temp worktree dir: %w", tmpErr)
		}
		workDir = filepath.Join(tmpParent, "wt")
		defer func() {
			_ = os.RemoveAll(tmpParent)
		}()

		err = git.CloneLocal(ctx, localRoot, workDir)
		if err != nil {
			return fmt.Errorf("creating detached worktree at %s: %w", remoteRef, err)
		}
		// A clone maps the source's local branches, not its remote-tracking
		// refs: resolve the base SHA in the source repo and reset the clone to it.
		baseRefSHA, refErr := git.ResolveRev(ctx, localRoot, remoteRef)
		if refErr != nil {
			return fmt.Errorf("resolving %s in %s: %w", remoteRef, localRoot, refErr)
		}
		err = git.ResetHardTo(ctx, workDir, baseRefSHA)
		if err != nil {
			return fmt.Errorf("checking out %s in temp worktree: %w", remoteRef, err)
		}
	}

	baseSHA, err := git.ResolveRev(ctx, workDir, "HEAD")
	if err != nil {
		return fmt.Errorf("resolving base SHA: %w", err)
	}

	// Transport URL for fetch/push: in --repo mode the temp clone's origin is
	// the clone URL; locally it comes from the source repo's remote config
	// (insteadOf-rewritten).
	transportURL := git.RewriteURL(ctx, eng.Cwd, cloneURL)
	if repo == "" {
		transportURL = git.TransportURL(ctx, localRoot, remote)
	}

	modPrefix, err := git.DetectModuleRoot(ctx, workDir, baseSHA)
	if err != nil {
		return fmt.Errorf("detecting module root in %s: %w", repo, err)
	}

	baseSigners, err := trust.LoadSignersFromGitTree(ctx, workDir, baseSHA, modPrefix)
	if err != nil {
		return err
	}
	if len(baseSigners) == 0 {
		return fmt.Errorf("%w in %s", trust.ErrNoSigners, git.PrefixPath(modPrefix, shared.SignersDir))
	}

	// Step 3: fetch PR head ref and verify HeadSHA when known.
	prRef := fmt.Sprintf("refs/pull/%d/head", prID)
	fetchHead, err := git.FetchRef(ctx, workDir, transportURL, prRef)
	if err != nil {
		return fmt.Errorf("fetching PR #%d (%s) from %s: %w", prID, prRef, remote, err)
	}

	if prMeta.HeadSHA != "" && fetchHead != prMeta.HeadSHA {
		return fmt.Errorf("PR #%d head SHA mismatch: GitHub reports %s, remote ref has %s (PR may have been force-pushed)",
			prID, git.ShortRev(prMeta.HeadSHA), git.ShortRev(fetchHead))
	}

	// Step 4: perform the merge in the isolated worktree.
	var verifiedFF trust.VerifiedCommit
	switch strategy {
	case "squash":
		// Stage the PR tree on top of the base commit (the squash result).
		err = git.StageTreeAsIndex(ctx, workDir, fetchHead)
		if err != nil {
			return fmt.Errorf("squash-merging PR #%d into %s: %w", prID, baseBranch, err)
		}
		differs, diffErr := git.IndexDiffersFromHead(ctx, workDir)
		if diffErr != nil {
			return diffErr
		}
		if !differs {
			return fmt.Errorf("PR #%d introduces no changes against %s", prID, baseBranch)
		}
	case "merge":
		// Stage the PR tree; the commit below gets both parents.
		err = git.StageTreeAsIndex(ctx, workDir, fetchHead)
		if err != nil {
			return fmt.Errorf("merging PR #%d into %s: %w", prID, baseBranch, err)
		}
		alreadyMerged, ancErr := git.IsAncestor(ctx, workDir, fetchHead, baseSHA)
		if ancErr != nil {
			return ancErr
		}
		if alreadyMerged {
			return fmt.Errorf("PR #%d is already merged into %s", prID, baseBranch)
		}
	case "ff":
		ffOK, ancErr := git.IsAncestor(ctx, workDir, baseSHA, fetchHead)
		if ancErr != nil {
			return ancErr
		}
		if !ffOK {
			return fmt.Errorf("fast-forwarding %s to PR #%d: not a fast-forward", baseBranch, prID)
		}
		verifiedFF, err = verifyFFCommits(ctx, workDir, baseSHA, fetchHead, baseSigners, modPrefix)
		if err != nil {
			return err
		}
		err = git.ResetHardTo(ctx, workDir, fetchHead)
		if err != nil {
			return fmt.Errorf("fast-forwarding %s to PR #%d: %w", baseBranch, prID, err)
		}
	}

	// Step 5: pre-push validation (signing key, immutability, CUE, package pointers, signers).
	if strategy != "ff" {
		_, err = verifyLocalSigningKey(ctx, workDir, baseSigners)
		if err != nil {
			return err
		}
	}

	newApps, err := checkMergeImmutability(ctx, workDir, baseSHA, fetchHead, strategy == "ff", modPrefix)
	if err != nil {
		return err
	}

	for _, relDir := range newApps {
		appDir := filepath.Join(workDir, filepath.FromSlash(relDir))
		err = render.ValidateChartDir(appDir, eng.RuntimeExtensions)
		if err != nil {
			return fmt.Errorf("validating CUE in %s: %w", relDir, err)
		}
		expectedRef, refErr := expectedChartRef(appDir)
		if refErr != nil {
			return fmt.Errorf("%s: %w", relDir, refErr)
		}
		err = render.ValidateChartExamples(ctx, eng.Out, appDir, expectedRef)
		if err != nil {
			return fmt.Errorf("%s: %w", relDir, err)
		}
	}

	pkgChanges, err := diffMergeEntries(ctx, workDir, baseSHA, fetchHead, strategy == "ff", git.PrefixPath(modPrefix, shared.PackagesDir))
	if err != nil {
		return err
	}
	if len(pkgChanges) > 0 {
		err = validatePackageChanges(workDir, modPrefix, pkgChanges, eng.RuntimeExtensions)
		if err != nil {
			return err
		}

		err = validateAllApps(workDir, modPrefix, eng.RuntimeExtensions)
		if err != nil {
			return fmt.Errorf("validating apps/ after package update: %w", err)
		}
	}

	signerChanges, err := inspectSignerChanges(ctx, workDir, baseSHA, fetchHead, strategy == "ff", modPrefix)
	if err != nil {
		return err
	}
	if len(signerChanges) > 0 {
		candSigners, loadErr := trust.LoadSigners(filepath.Join(workDir, filepath.FromSlash(git.PrefixPath(modPrefix, shared.SignersDir))))
		if loadErr != nil {
			return loadErr
		}
		if len(candSigners) == 0 {
			return fmt.Errorf("%w: merge would leave signers/ empty", trust.ErrNoSigners)
		}
	}

	allChanges, err := diffMergeEntries(ctx, workDir, baseSHA, fetchHead, strategy == "ff")
	if err != nil {
		return err
	}

	targetLabel := remote
	if repo != "" {
		targetLabel = repo
	}

	err = printMergeSummary(eng.Out, prID, prMeta.Title, targetLabel, baseBranch, strategy, newApps, allChanges, signerChanges, modPrefix)
	if err != nil {
		return err
	}

	if opts.DryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run ok: PR #%d passed validation, immutability, and signer checks\n", prID)
		return err
	}

	if !opts.Yes {
		ans, promptErr := eng.PromptLine(fmt.Sprintf("Merge and push PR #%d to %s/%s? (y/n)", prID, targetLabel, baseBranch), "n")
		if promptErr != nil {
			return promptErr
		}
		if !strings.EqualFold(ans, "y") && !strings.EqualFold(ans, "yes") {
			return fmt.Errorf("aborted by user")
		}
	}

	verified := verifiedFF
	if strategy != "ff" {
		commitMsg := buildMergeCommitMessage(ctx, workDir, prID, strategy, opts.Message, prMeta, fetchHead)
		if strategy == "merge" {
			_, err = git.CommitSignedParents(ctx, workDir, commitMsg, []string{baseSHA, fetchHead})
		} else {
			_, err = git.CommitSigned(ctx, workDir, commitMsg)
		}
		if err != nil {
			return fmt.Errorf("creating signed commit: %w", err)
		}

		verified, err = trust.VerifyCommit(ctx, workDir, "HEAD", baseSigners, modPrefix)
		if err != nil {
			return fmt.Errorf("self-verifying merge commit: %w", err)
		}
	}

	headSHA, err := git.ResolveRev(ctx, workDir, "HEAD")
	if err != nil {
		return fmt.Errorf("resolving merged HEAD: %w", err)
	}

	err = git.PushRef(ctx, workDir, transportURL, "HEAD", baseBranch, false)
	if err != nil {
		return fmt.Errorf("pushing to %s/%s: %w", targetLabel, baseBranch, err)
	}

	_, err = fmt.Fprintf(eng.Out, "merged PR #%d into %s/%s (%s, signed by %s %s)\n",
		prID, targetLabel, baseBranch, git.ShortRev(headSHA), verified.SignerName, verified.Fingerprint)
	return err
}

// ParsePRArg resolves a PR number and optional repo from a PR ID, #ID, or URL.
func ParsePRArg(arg string, repoFlag string) (int, string, error) {
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		return 0, "", fmt.Errorf("pull request ID or URL is required")
	}

	normRepo := strings.TrimSuffix(strings.Trim(strings.TrimSpace(repoFlag), "/"), ".git")

	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		u, err := url.Parse(trimmed)
		if err != nil || u.Host == "" {
			return 0, "", fmt.Errorf("invalid pull request URL %q", arg)
		}

		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 4 || (parts[2] != "pull" && parts[2] != "pulls") {
			return 0, "", fmt.Errorf("invalid pull request URL %q (expected https://<host>/<owner>/<repo>/pull/<id>)", arg)
		}

		id, err := strconv.Atoi(parts[3])
		if err != nil || id <= 0 {
			return 0, "", fmt.Errorf("invalid pull request number %q in URL %q", parts[3], arg)
		}

		urlRepo := u.Host + "/" + parts[0] + "/" + parts[1]
		if normRepo != "" && normRepo != urlRepo {
			return 0, "", fmt.Errorf("conflicting --repo %q and pull request URL repo %q", normRepo, urlRepo)
		}

		return id, urlRepo, nil
	}

	numStr := strings.TrimPrefix(trimmed, "#")
	id, err := strconv.Atoi(numStr)
	if err != nil || id <= 0 {
		return 0, "", fmt.Errorf("invalid pull request ID %q (expected number, #number, or PR URL)", arg)
	}

	return id, normRepo, nil
}

func extractHostAndOwnerRepo(repo string) (string, string) {
	trimmed := strings.TrimSuffix(strings.Trim(strings.TrimSpace(repo), "/"), ".git")
	host, rest, ok := strings.Cut(trimmed, "/")
	if !ok || host == "" || !strings.Contains(rest, "/") {
		return "", ""
	}

	return host, rest
}

func verifyFFCommits(ctx context.Context, workDir string, baseSHA string, fetchHead string, baseSigners []trust.Signer, modPrefix string) (trust.VerifiedCommit, error) {
	out, err := git.RevList(ctx, workDir, git.RevListOptions{Range: baseSHA + ".." + fetchHead, Reverse: true})
	if err != nil {
		return trust.VerifiedCommit{}, fmt.Errorf("listing PR commits: %w", err)
	}

	commits := splitNonEmpty(out)
	if len(commits) == 0 {
		return trust.VerifiedCommit{}, fmt.Errorf("PR has no new commits to fast-forward")
	}

	// Only reload signers/ on commits that actually touch signers/.
	signersOut, err := git.RevList(ctx, workDir, git.RevListOptions{Range: baseSHA + ".." + fetchHead, Path: git.PrefixPath(modPrefix, shared.SignersDir)})
	if err != nil {
		return trust.VerifiedCommit{}, fmt.Errorf("listing signers commits: %w", err)
	}
	signersCommits := make(map[string]struct{})
	for _, line := range splitNonEmpty(signersOut) {
		signersCommits[line] = struct{}{}
	}

	active := baseSigners
	var lastVerified trust.VerifiedCommit
	for _, sha := range commits {
		lastVerified, err = trust.VerifyCommit(ctx, workDir, sha, active, modPrefix)
		if err != nil {
			return trust.VerifiedCommit{}, fmt.Errorf("fast-forward requires all PR commits to be signed by a trusted signer: %w", err)
		}

		_, touchedSigners := signersCommits[sha]
		if touchedSigners {
			updated, loadErr := trust.LoadSignersFromGitTree(ctx, workDir, sha, modPrefix)
			if loadErr != nil {
				return trust.VerifiedCommit{}, loadErr
			}
			if len(updated) == 0 {
				return trust.VerifiedCommit{}, fmt.Errorf("%w: commit %s emptied signers/", trust.ErrNoSigners, sha)
			}
			active = updated
		}
	}

	return lastVerified, nil
}

// diffMergeEntries lists the name-status changes of the merge: baseSHA against
// HEAD for fast-forward, or against the staged PR tree (fetchHead) otherwise.
func diffMergeEntries(ctx context.Context, workDir string, baseSHA string, fetchHead string, isFF bool, paths ...string) ([]diffEntry, error) {
	other := fetchHead
	if isFF {
		other = "HEAD"
	}
	changes, err := git.DiffNameStatus(ctx, workDir, baseSHA, other, paths...)
	if err != nil {
		return nil, fmt.Errorf("inspecting merge diff: %w", err)
	}
	entries := make([]diffEntry, 0, len(changes))
	for _, ch := range changes {
		entries = append(entries, diffEntry{status: ch.Status, path: ch.Path})
	}
	return entries, nil
}

func splitNonEmpty(in []string) []string {
	var out []string
	for _, s := range in {
		if strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func checkMergeImmutability(ctx context.Context, workDir string, baseSHA string, fetchHead string, isFF bool, modPrefix string) ([]string, error) {
	// Monorepos keep chart versions under apps/ and package versions under
	// packages/<kind>/; vendor repos keep both under the module root itself
	// (octo/vX/rN), excluding cue.mod/signers.
	pathspec := []string{shared.AppsDir, shared.PackagesDir}
	if modPrefix != "" {
		pathspec = []string{modPrefix}
	}
	entries, err := diffMergeEntries(ctx, workDir, baseSHA, fetchHead, isFF, pathspec...)
	if err != nil {
		return nil, err
	}

	skipPrefixes := []string{shared.CueModDir + "/", shared.SignersDir + "/"}
	pkgPrefix := git.PrefixPath(modPrefix, shared.PackagesDir) + "/"
	if modPrefix != "" {
		for i, p := range skipPrefixes {
			skipPrefixes[i] = modPrefix + "/" + p
		}
	}

	appSet := make(map[string]struct{})
	pkgSet := make(map[string]struct{})

	for _, e := range entries {
		skip := false
		for _, p := range skipPrefixes {
			if strings.HasPrefix(e.path, p) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		chartDir, ver, ok := parseReleaseEntry(e.path, modPrefix)
		if ok && strings.HasPrefix(e.path, pkgPrefix) {
			// Version dirs are as immutable as app releases; the package's own
			// surface (package.cue, README.md) stays editable.
			if e.status != "A" {
				return nil, fmt.Errorf("%w: %s has status %s (files inside a released version dir are immutable)",
					ErrImmutabilityViolation, e.path, e.status)
			}
			pkgSet[chartDir+"/"+ver.String()] = struct{}{}
			continue
		}
		if strings.HasPrefix(e.path, pkgPrefix) {
			continue
		}
		if e.status != "A" {
			return nil, fmt.Errorf("%w: %s has status %s (existing files under %s are immutable)",
				ErrImmutabilityViolation, e.path, e.status, pathspec)
		}
		if !ok {
			continue
		}

		appSet[chartDir+"/"+ver.String()] = struct{}{}
	}

	newApps := slices.Sorted(maps.Keys(appSet))
	for _, relDir := range newApps {
		exists, checkErr := git.PathExistsAt(ctx, workDir, baseSHA, relDir)
		if checkErr != nil {
			return nil, checkErr
		}
		if exists {
			return nil, fmt.Errorf("%w: %s already exists on base (cannot add files to a released version)",
				ErrAlreadyPublished, relDir)
		}
	}

	for _, relDir := range slices.Sorted(maps.Keys(pkgSet)) {
		exists, checkErr := git.PathExistsAt(ctx, workDir, baseSHA, relDir)
		if checkErr != nil {
			return nil, checkErr
		}
		if exists {
			return nil, fmt.Errorf("%w: %s already exists on base (cannot add files to a released version)",
				ErrAlreadyPublished, relDir)
		}
	}

	return newApps, nil
}

// parseReleaseEntry splits a git-root-relative path of a newly added file into
// its chart directory and version. modPrefix "" parses monorepo apps/... and
// packages/... paths; otherwise vendor <modPrefix>/vX/rN/... paths plus any
// chart path under the module root, trying ParseChartPath on the
// prefix-stripped remainder first so a vendored package path is not swallowed
// as the module root's own version.
func parseReleaseEntry(path string, modPrefix string) (string, git.Version, bool) {
	if modPrefix == "" {
		_, chartDir, ver, ok := git.ParseChartPath(path)
		return chartDir, ver, ok
	}
	rest, hasPrefix := strings.CutPrefix(path, modPrefix+"/")
	if !hasPrefix {
		return "", git.Version{}, false
	}
	_, chartDir, ver, ok := git.ParseChartPath(rest)
	if ok {
		return modPrefix + "/" + chartDir, ver, true
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 3 {
		return "", git.Version{}, false
	}
	ver, err := git.ParseVersion(parts[0] + "/" + parts[1])
	if err != nil || ver.Revision < 1 {
		return "", git.Version{}, false
	}
	return modPrefix, ver, true
}

// validatePackageChanges validates the changed package paths of a merge. A path
// inside a <name>/<semver>/r<N> version dir groups to that dir (chart
// validation plus the ver package clause), the package's own package.cue is
// validated by loading the pkg instance so every binding resolves, and any
// other entry under the package must be a version dir, package.cue, or an
// allowlisted non-CUE file. A deleted entry whose package no longer holds a
// package.cue is allowed: a retiring package has no manifest left to check,
// and broken importers are caught by validateAllApps.
func validatePackageChanges(workDir string, modPrefix string, changes []diffEntry, runtimeExtensions []string) error {
	packagesRoot := filepath.Join(workDir, filepath.FromSlash(git.PrefixPath(modPrefix, shared.PackagesDir)))
	rootRel := func(dir string) string {
		out, err := filepath.Rel(workDir, dir)
		if err != nil {
			return dir
		}
		return filepath.ToSlash(out)
	}

	validated := make(map[string]struct{})
	for _, e := range changes {
		abs := filepath.Join(workDir, filepath.FromSlash(e.path))

		// The package is the nearest ancestor dir holding package.cue.
		pkgDir := ""
		for d := filepath.Dir(abs); strings.HasPrefix(d, packagesRoot+string(filepath.Separator)); d = filepath.Dir(d) {
			if _, statErr := os.Stat(filepath.Join(d, "package.cue")); statErr == nil {
				pkgDir = d
				break
			}
		}
		if pkgDir == "" {
			if e.status == "D" {
				continue
			}
			return fmt.Errorf("%s: no package.cue in any directory above it (entries under packages/ must live in a package)", e.path)
		}

		rel, relErr := filepath.Rel(pkgDir, abs)
		if relErr != nil {
			return relErr
		}
		segments := strings.Split(filepath.ToSlash(rel), "/")

		switch {
		case len(segments) == 1 && segments[0] == "package.cue":
			if _, done := validated[pkgDir]; done {
				continue
			}
			err := render.ValidatePackageManifest(pkgDir)
			if err != nil {
				return fmt.Errorf("validating package %s: %w", rootRel(pkgDir), err)
			}
			validated[pkgDir] = struct{}{}
		case len(segments) >= 2 && git.ValidateVersionSegment(segments[0]) == nil:
			ver, verErr := git.ParseVersion(segments[0] + "/" + segments[1])
			if verErr != nil || ver.Revision < 1 {
				return fmt.Errorf("%s: version dir %s has no r<N> revision", e.path, segments[0])
			}
			verDir := filepath.Join(pkgDir, segments[0], segments[1])
			if _, done := validated[verDir]; done {
				continue
			}
			err := render.ValidatePackageVersionDir(verDir, runtimeExtensions)
			if err != nil {
				return fmt.Errorf("validating package version %s: %w", rootRel(verDir), err)
			}
			validated[verDir] = struct{}{}
		case len(segments) == 1 && slices.Contains(render.PackageAllowlist(), segments[0]):
			continue
		default:
			return fmt.Errorf("%s: not a version dir, package.cue, or a listed non-CUE file (%s)", e.path, strings.Join(render.PackageAllowlist(), ", "))
		}
	}

	return nil
}

func validateAllApps(repoRoot string, modPrefix string, runtimeExtensions []string) error {
	appsDir := filepath.Join(repoRoot, filepath.FromSlash(git.PrefixPath(modPrefix, shared.AppsDir)))
	if modPrefix != "" {
		// Vendor repos keep versions directly under the module root.
		appsDir = filepath.Join(repoRoot, filepath.FromSlash(modPrefix))
	}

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
		versions, discErr := git.DiscoverVersions(dir)
		if discErr != nil {
			return discErr
		}
		for _, v := range versions {
			verDir := filepath.Join(dir, v.Semver, fmt.Sprintf("r%d", v.Revision))
			relDir, relErr := filepath.Rel(repoRoot, verDir)
			if relErr != nil {
				return relErr
			}
			err := render.ValidateChartDir(verDir, runtimeExtensions)
			if err != nil {
				return fmt.Errorf("%s: %w", filepath.ToSlash(relDir), err)
			}
		}
		return nil
	})
	return err
}

func inspectSignerChanges(ctx context.Context, workDir string, baseSHA string, fetchHead string, isFF bool, modPrefix string) ([]signerChange, error) {
	signersGitPath := git.PrefixPath(modPrefix, shared.SignersDir)
	entries, err := diffMergeEntries(ctx, workDir, baseSHA, fetchHead, isFF, signersGitPath)
	if err != nil {
		return nil, err
	}

	changes := make([]signerChange, 0, len(entries))
	for _, e := range entries {
		sc := signerChange{
			status: e.status,
			path:   e.path,
		}
		if strings.HasSuffix(e.path, ".pub") {
			var raw []byte
			if e.status == "D" {
				raw, err = git.CatFileBlob(ctx, workDir, baseSHA, e.path)
			} else {
				raw, err = os.ReadFile(filepath.Join(workDir, filepath.FromSlash(e.path)))
			}
			if err != nil {
				return nil, fmt.Errorf("reading signer %s: %w", e.path, err)
			}
			parsed, parseErr := trust.ParseSigner(strings.TrimPrefix(e.path, signersGitPath+"/"), raw)
			if parseErr != nil {
				return nil, fmt.Errorf("invalid signer key %s: %w", e.path, parseErr)
			}
			sc.fingerprint = parsed.Fingerprint
		}
		changes = append(changes, sc)
	}

	return changes, nil
}

func printMergeSummary(
	w io.Writer,
	prID int,
	title string,
	targetLabel string,
	baseBranch string,
	strategy string,
	newApps []string,
	allChanges []diffEntry,
	signerChanges []signerChange,
	modPrefix string,
) error {
	header := fmt.Sprintf("PR #%d", prID)
	if title != "" {
		header += ": " + title
	}
	_, err := fmt.Fprintf(w, "%s\n  target:   %s (%s)\n  strategy: %s\n", header, targetLabel, baseBranch, strategy)
	if err != nil {
		return err
	}

	if len(newApps) > 0 {
		_, err = fmt.Fprintf(w, "  apps:     %s\n", strings.Join(newApps, ", "))
		if err != nil {
			return err
		}
	}

	var pkgPaths []string
	pkgPrefix := git.PrefixPath(modPrefix, shared.PackagesDir) + "/"
	for _, e := range allChanges {
		if strings.HasPrefix(e.path, pkgPrefix) {
			pkgPaths = append(pkgPaths, e.path)
		}
	}
	if len(pkgPaths) > 0 {
		_, err = fmt.Fprintf(w, "  packages: %s\n", strings.Join(pkgPaths, ", "))
		if err != nil {
			return err
		}
	}

	_, err = fmt.Fprintf(w, "  files:    %d changed\n", len(allChanges))
	if err != nil {
		return err
	}

	if len(signerChanges) > 0 {
		_, err = fmt.Fprintf(w, "\nWARNING: this PR modifies signers/:\n")
		if err != nil {
			return err
		}
		for _, sc := range signerChanges {
			if sc.fingerprint != "" {
				_, err = fmt.Fprintf(w, "  %s  %s  %s\n", sc.status, sc.path, sc.fingerprint)
			} else {
				_, err = fmt.Fprintf(w, "  %s  %s\n", sc.status, sc.path)
			}
			if err != nil {
				return err
			}
		}
	}

	return nil
}

func buildMergeCommitMessage(ctx context.Context, workDir string, prID int, strategy string, customMsg string, prMeta git.PRInfo, fetchHead string) string {
	if strings.TrimSpace(customMsg) != "" {
		return customMsg
	}

	subject := fmt.Sprintf("Merge PR #%d", prID)
	if prMeta.Title != "" {
		subject = fmt.Sprintf("%s (#%d)", prMeta.Title, prID)
	}

	if strategy != "squash" {
		return subject
	}

	// The forge's normalized user has no numeric ID, so the Co-authored-by
	// identity comes from the PR head commit's author.
	authorName, authorEmail, err := git.CommitAuthor(ctx, workDir, fetchHead)
	if err != nil {
		authorName, authorEmail = "", ""
	}

	localEmail := git.ConfigValue(ctx, workDir, "user.email")
	if authorName != "" && authorEmail != "" && authorEmail != localEmail {
		return fmt.Sprintf("%s\n\nCo-authored-by: %s <%s>", subject, authorName, authorEmail)
	}

	return subject
}
