package main

import (
	"bytes"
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

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/config"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/trust"
)

var errImmutabilityViolation = errors.New("immutability violation")

type mergeArgs struct {
	prArg     string
	repo      string
	remote    string
	remoteSet bool
	base      string
	strategy  string
	message   string
	dryRun    bool
	yes       bool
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

func mergeCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:      "merge",
		Usage:     "Fetch a chart PR, validate immutability and CUE charts, SSH-sign locally, and push",
		ArgsUsage: "<pr-id>",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "repo",
				Usage: "Target chart repository (<host>/<owner>/<repo>) when running outside a local checkout",
			},
			&cli.StringFlag{
				Name:  "remote",
				Usage: "Git remote name when running inside a local checkout",
				Value: "origin",
			},
			&cli.StringFlag{
				Name:  "base",
				Usage: "Target branch to merge into (default: PR base or remote HEAD)",
			},
			&cli.StringFlag{
				Name:  "strategy",
				Usage: "Merge strategy: squash, merge, or ff",
				Value: "squash",
			},
			&cli.StringFlag{
				Name:    "message",
				Aliases: []string{"m"},
				Usage:   "Custom commit message for squash or merge",
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Run fetch, merge, immutability, CUE, and signer checks without pushing",
			},
			&cli.BoolFlag{
				Name:    "yes",
				Aliases: []string{"y"},
				Usage:   "Skip interactive summary confirmation prompt",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() != 1 {
				return fmt.Errorf("usage: octoctl octo chart merge [options] <pr-id>")
			}

			return runMerge(ctx, eng, mergeArgs{
				prArg:     cmd.Args().Get(0),
				repo:      cmd.String("repo"),
				remote:    cmd.String("remote"),
				remoteSet: cmd.IsSet("remote"),
				base:      cmd.String("base"),
				strategy:  cmd.String("strategy"),
				message:   cmd.String("message"),
				dryRun:    cmd.Bool("dry-run"),
				yes:       cmd.Bool("yes"),
			})
		},
	}
}

func parsePRArg(arg string, repoFlag string) (int, string, error) {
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

func runMerge(ctx context.Context, eng *octo.Engine, args mergeArgs) error {
	strategy := strings.ToLower(strings.TrimSpace(args.strategy))
	if strategy == "" {
		strategy = "squash"
	}
	if strategy != "squash" && strategy != "merge" && strategy != "ff" {
		return fmt.Errorf("invalid --strategy %q (expected squash, merge, or ff)", args.strategy)
	}

	prID, repo, err := parsePRArg(args.prArg, args.repo)
	if err != nil {
		return err
	}
	if repo != "" && args.remoteSet {
		return fmt.Errorf("--remote cannot be used with --repo or a pull request URL")
	}

	var localRoot string
	remote := strings.TrimSpace(args.remote)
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
		localRoot = findChartRepoRoot(eng.Cwd)
		if localRoot == "" {
			return fmt.Errorf("no cue.mod/module.cue found above %s (pass --repo <host>/<owner>/<repo> to merge outside a local checkout)", eng.Cwd)
		}
		if !gitCommandSucceeds(ctx, localRoot, "rev-parse", "--git-dir") {
			return fmt.Errorf("%s is not a Git repository", localRoot)
		}

		// Raw configured URL: `remote get-url` would apply url.insteadOf
		// rewrites meant for transport, not for forge resolution.
		urlOut, urlErr := git.Run(ctx, localRoot, "config", "--get", "remote."+remote+".url")
		if urlErr != nil {
			return fmt.Errorf("resolving remote %s: %w", remote, urlErr)
		}
		forgeURL = strings.TrimSpace(string(urlOut))
		_, ownerRepo = parseRepoFromGitURL(forgeURL)
		if ownerRepo == "" {
			_, ownerRepo = extractHostAndOwnerRepo(readCueModulePath(localRoot))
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

		_, err = git.Run(ctx, "", "clone", "--no-tags", cloneURL, tmpDir)
		if err != nil {
			return fmt.Errorf("cloning %s: %w", cloneURL, err)
		}
		workDir = tmpDir

		baseBranch = resolveMergeBaseBranch(ctx, workDir, remote, args.base, prMeta.BaseRef)
		remoteRef := fmt.Sprintf("refs/remotes/%s/%s", remote, baseBranch)
		if !gitCommandSucceeds(ctx, workDir, "rev-parse", "--verify", remoteRef) {
			return fmt.Errorf("base branch %q not found on %s", baseBranch, repo)
		}
		_, err = git.Run(ctx, workDir, "checkout", "--detach", remoteRef)
		if err != nil {
			return fmt.Errorf("checking out %s: %w", remoteRef, err)
		}
	} else {
		_, err = git.Run(ctx, localRoot, "fetch", "--no-tags", remote)
		if err != nil {
			return fmt.Errorf("fetching remote %s: %w", remote, err)
		}

		baseBranch = resolveMergeBaseBranch(ctx, localRoot, remote, args.base, prMeta.BaseRef)
		remoteRef := fmt.Sprintf("refs/remotes/%s/%s", remote, baseBranch)
		if !gitCommandSucceeds(ctx, localRoot, "rev-parse", "--verify", remoteRef) {
			return fmt.Errorf("base branch %q not found on %s", baseBranch, remote)
		}

		tmpParent, tmpErr := os.MkdirTemp("", "octoctl-merge-*")
		if tmpErr != nil {
			return fmt.Errorf("creating temp worktree dir: %w", tmpErr)
		}
		workDir = filepath.Join(tmpParent, "wt")
		defer func() {
			_, _ = git.Run(context.Background(), localRoot, "worktree", "remove", "--force", workDir)
			_ = os.RemoveAll(tmpParent)
		}()

		_, err = git.Run(ctx, localRoot, "worktree", "add", "--detach", workDir, remoteRef)
		if err != nil {
			return fmt.Errorf("creating detached worktree at %s: %w", remoteRef, err)
		}
	}

	baseSHAOut, err := git.Run(ctx, workDir, "rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("resolving base SHA: %w", err)
	}
	baseSHA := strings.TrimSpace(string(baseSHAOut))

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
	_, err = git.Run(ctx, workDir, "fetch", "--no-tags", remote, prRef)
	if err != nil {
		return fmt.Errorf("fetching PR #%d (%s) from %s: %w", prID, prRef, remote, err)
	}

	fetchHeadOut, err := git.Run(ctx, workDir, "rev-parse", "FETCH_HEAD")
	if err != nil {
		return fmt.Errorf("resolving FETCH_HEAD: %w", err)
	}
	fetchHead := strings.TrimSpace(string(fetchHeadOut))

	if prMeta.HeadSHA != "" && fetchHead != prMeta.HeadSHA {
		return fmt.Errorf("PR #%d head SHA mismatch: GitHub reports %s, remote ref has %s (PR may have been force-pushed)",
			prID, shortRev(prMeta.HeadSHA), shortRev(fetchHead))
	}

	// Step 4: perform the merge in the isolated worktree.
	var verifiedFF trust.VerifiedCommit
	switch strategy {
	case "squash":
		_, err = git.Run(ctx, workDir, "merge", "--squash", "FETCH_HEAD")
		if err != nil {
			return fmt.Errorf("squash-merging PR #%d into %s: %w", prID, baseBranch, err)
		}
		if gitCommandSucceeds(ctx, workDir, "diff", "--cached", "--quiet") {
			return fmt.Errorf("PR #%d introduces no changes against %s", prID, baseBranch)
		}
	case "merge":
		_, err = git.Run(ctx, workDir, "merge", "--no-ff", "--no-commit", "FETCH_HEAD")
		if err != nil {
			return fmt.Errorf("merging PR #%d into %s: %w", prID, baseBranch, err)
		}
		if !gitCommandSucceeds(ctx, workDir, "rev-parse", "--verify", "MERGE_HEAD") {
			return fmt.Errorf("PR #%d is already merged into %s", prID, baseBranch)
		}
	case "ff":
		verifiedFF, err = verifyFFCommits(ctx, workDir, baseSHA, fetchHead, baseSigners, modPrefix)
		if err != nil {
			return err
		}
		_, err = git.Run(ctx, workDir, "merge", "--ff-only", "FETCH_HEAD")
		if err != nil {
			return fmt.Errorf("fast-forwarding %s to PR #%d: %w", baseBranch, prID, err)
		}
	}

	// Step 5: pre-push validation (signing key, immutability, CUE, library pointers, signers).
	if strategy != "ff" {
		_, err = verifyLocalSigningKey(ctx, workDir, baseSigners)
		if err != nil {
			return err
		}
	}

	newApps, err := checkMergeImmutability(ctx, workDir, baseSHA, strategy == "ff", modPrefix)
	if err != nil {
		return err
	}

	for _, relDir := range newApps {
		appDir := filepath.Join(workDir, filepath.FromSlash(relDir))
		err = validateChartDir(appDir)
		if err != nil {
			return fmt.Errorf("validating CUE in %s: %w", relDir, err)
		}
		expectedRef, refErr := expectedChartRef(appDir)
		if refErr != nil {
			return fmt.Errorf("%s: %w", relDir, refErr)
		}
		err = validateChartExamples(ctx, eng, appDir, expectedRef)
		if err != nil {
			return fmt.Errorf("%s: %w", relDir, err)
		}
	}

	libChanges, err := diffMergeEntries(ctx, workDir, baseSHA, strategy == "ff", git.PrefixPath(modPrefix, shared.LibraryDir))
	if err != nil {
		return err
	}
	if len(libChanges) > 0 {
		libTrackSet := make(map[string]struct{})
		trackDepth := 3 // <modPrefix>/library/<pkg>/<track>
		if modPrefix != "" {
			trackDepth = 4
		}
		for _, e := range libChanges {
			parts := strings.Split(e.path, "/")
			if len(parts) > trackDepth {
				libTrackSet[strings.Join(parts[:trackDepth], "/")] = struct{}{}
			}
		}
		for _, relTrack := range slices.Sorted(maps.Keys(libTrackSet)) {
			trackDir := filepath.Join(workDir, filepath.FromSlash(relTrack))
			info, statErr := os.Stat(trackDir)
			if statErr != nil || !info.IsDir() {
				continue
			}
			err = validateChartDir(trackDir)
			if err != nil {
				return fmt.Errorf("validating CUE in %s: %w", relTrack, err)
			}
		}

		err = validateAllApps(workDir, modPrefix)
		if err != nil {
			return fmt.Errorf("validating apps/ after library update: %w", err)
		}
	}

	signerChanges, err := inspectSignerChanges(ctx, workDir, baseSHA, strategy == "ff", modPrefix)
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

	allChanges, err := diffMergeEntries(ctx, workDir, baseSHA, strategy == "ff")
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

	if args.dryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run ok: PR #%d passed validation, immutability, and signer checks\n", prID)
		return err
	}

	if !args.yes {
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
		commitMsg := buildMergeCommitMessage(ctx, workDir, prID, strategy, args.message, prMeta)
		_, err = git.Run(ctx, workDir, "commit", "-S", "-m", commitMsg)
		if err != nil {
			return fmt.Errorf("creating signed commit: %w", err)
		}

		verified, err = trust.VerifyCommit(ctx, workDir, "HEAD", baseSigners, modPrefix)
		if err != nil {
			return fmt.Errorf("self-verifying merge commit: %w", err)
		}
	}

	headOut, err := git.Run(ctx, workDir, "rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("resolving merged HEAD: %w", err)
	}
	headSHA := strings.TrimSpace(string(headOut))

	_, err = git.Run(ctx, workDir, "push", remote, fmt.Sprintf("HEAD:refs/heads/%s", baseBranch))
	if err != nil {
		return fmt.Errorf("pushing to %s/%s: %w", targetLabel, baseBranch, err)
	}

	_, err = fmt.Fprintf(eng.Out, "merged PR #%d into %s/%s (%s, signed by %s %s)\n",
		prID, targetLabel, baseBranch, shortRev(headSHA), verified.SignerName, verified.Fingerprint)
	return err
}

func extractHostAndOwnerRepo(repo string) (string, string) {
	trimmed := strings.TrimSuffix(strings.Trim(strings.TrimSpace(repo), "/"), ".git")
	host, rest, ok := strings.Cut(trimmed, "/")
	if !ok || host == "" || !strings.Contains(rest, "/") {
		return "", ""
	}

	return host, rest
}

func parseRepoFromGitURL(rawURL string) (string, string) {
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

func resolveMergeBaseBranch(ctx context.Context, repoDir string, remote string, explicitBase string, prBase string) string {
	b := strings.TrimSpace(explicitBase)
	if b != "" {
		return b
	}
	b = strings.TrimSpace(prBase)
	if b != "" {
		return b
	}

	out, err := git.Run(ctx, repoDir, "symbolic-ref", "--short", fmt.Sprintf("refs/remotes/%s/HEAD", remote))
	if err == nil {
		ref := strings.TrimSpace(string(out))
		branch, ok := strings.CutPrefix(ref, remote+"/")
		if ok && branch != "" {
			return branch
		}
	}

	return "main"
}

func verifyFFCommits(ctx context.Context, workDir string, baseSHA string, fetchHead string, baseSigners []trust.Signer, modPrefix string) (trust.VerifiedCommit, error) {
	out, err := git.Run(ctx, workDir, "rev-list", "--reverse", baseSHA+".."+fetchHead)
	if err != nil {
		return trust.VerifiedCommit{}, fmt.Errorf("listing PR commits: %w", err)
	}

	var commits []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			commits = append(commits, line)
		}
	}
	if len(commits) == 0 {
		return trust.VerifiedCommit{}, fmt.Errorf("PR has no new commits to fast-forward")
	}

	// Only reload signers/ on commits that actually touch signers/.
	signersOut, err := git.Run(ctx, workDir, "rev-list", baseSHA+".."+fetchHead, "--", git.PrefixPath(modPrefix, shared.SignersDir))
	if err != nil {
		return trust.VerifiedCommit{}, fmt.Errorf("listing signers commits: %w", err)
	}
	signersCommits := make(map[string]struct{})
	for _, line := range strings.Split(strings.TrimSpace(string(signersOut)), "\n") {
		if line != "" {
			signersCommits[line] = struct{}{}
		}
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

func diffMergeEntries(ctx context.Context, workDir string, baseSHA string, isFF bool, paths ...string) ([]diffEntry, error) {
	args := []string{"diff"}
	if isFF {
		args = append(args, "--name-status", "--no-renames", "-z", baseSHA, "HEAD")
	} else {
		args = append(args, "--cached", "--name-status", "--no-renames", "-z", baseSHA)
	}
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, paths...)
	}

	out, err := git.Run(ctx, workDir, args...)
	if err != nil {
		return nil, fmt.Errorf("inspecting merge diff: %w", err)
	}

	trimmed := bytes.TrimRight(out, "\x00")
	if len(trimmed) == 0 {
		return nil, nil
	}

	parts := bytes.Split(trimmed, []byte{0})
	entries := make([]diffEntry, 0, len(parts)/2)
	for i := 0; i+1 < len(parts); i += 2 {
		entries = append(entries, diffEntry{
			status: string(parts[i]),
			path:   string(parts[i+1]),
		})
	}

	return entries, nil
}

func checkMergeImmutability(ctx context.Context, workDir string, baseSHA string, isFF bool, modPrefix string) ([]string, error) {
	// Monorepos keep chart versions under apps/; vendor repos under the
	// module root itself (octo/vX/rN), excluding cue.mod/signers/library.
	pathspec := shared.AppsDir
	if modPrefix != "" {
		pathspec = modPrefix
	}
	entries, err := diffMergeEntries(ctx, workDir, baseSHA, isFF, pathspec)
	if err != nil {
		return nil, err
	}

	skipPrefixes := []string{"cue.mod/", "signers/", "library/"}
	if modPrefix != "" {
		for i, p := range skipPrefixes {
			skipPrefixes[i] = modPrefix + "/" + p
		}
	}

	appSet := make(map[string]struct{})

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
		if e.status != "A" {
			return nil, fmt.Errorf("%w: %s has status %s (existing files under %s are immutable)",
				errImmutabilityViolation, e.path, e.status, pathspec)
		}

		chartDir, ver, ok := parseReleaseEntry(e.path, modPrefix)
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
				errAlreadyPublished, relDir)
		}
	}

	return newApps, nil
}

// parseReleaseEntry splits a git-root-relative path of a newly added file into
// its chart dir and version. modPrefix "" parses monorepo apps/... paths;
// otherwise vendor <modPrefix>/vX/rN/... paths.
func parseReleaseEntry(path string, modPrefix string) (string, git.Version, bool) {
	if modPrefix == "" {
		_, chartDir, ver, ok := git.ParseChartPath(path)
		return chartDir, ver, ok
	}
	parts := strings.Split(path, "/")
	if len(parts) < 3 || parts[0] != modPrefix {
		return "", git.Version{}, false
	}
	ver, err := git.ParseVersion(parts[1] + "/" + parts[2])
	if err != nil || ver.Revision < 1 {
		return "", git.Version{}, false
	}
	return modPrefix, ver, true
}

func validateAllApps(repoRoot string, modPrefix string) error {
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
			err := validateChartDir(verDir)
			if err != nil {
				return fmt.Errorf("%s: %w", filepath.ToSlash(relDir), err)
			}
		}
		return nil
	})
	return err
}

func inspectSignerChanges(ctx context.Context, workDir string, baseSHA string, isFF bool, modPrefix string) ([]signerChange, error) {
	signersGitPath := git.PrefixPath(modPrefix, shared.SignersDir)
	entries, err := diffMergeEntries(ctx, workDir, baseSHA, isFF, signersGitPath)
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
				raw, err = git.Run(ctx, workDir, "cat-file", "blob", baseSHA+":"+e.path)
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

	var libPaths []string
	libPrefix := git.PrefixPath(modPrefix, shared.LibraryDir) + "/"
	for _, e := range allChanges {
		if strings.HasPrefix(e.path, libPrefix) {
			libPaths = append(libPaths, e.path)
		}
	}
	if len(libPaths) > 0 {
		_, err = fmt.Fprintf(w, "  library:  %s\n", strings.Join(libPaths, ", "))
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

func buildMergeCommitMessage(ctx context.Context, workDir string, prID int, strategy string, customMsg string, prMeta git.PRInfo) string {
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
	var authorName, authorEmail string
	out, err := git.Run(ctx, workDir, "log", "-1", "--format=%an%n%ae", "FETCH_HEAD")
	if err == nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) == 2 {
			authorName = lines[0]
			authorEmail = lines[1]
		}
	}

	localEmail := gitConfigValue(ctx, workDir, "user.email")
	if authorName != "" && authorEmail != "" && authorEmail != localEmail {
		return fmt.Sprintf("%s\n\nCo-authored-by: %s <%s>", subject, authorName, authorEmail)
	}

	return subject
}
