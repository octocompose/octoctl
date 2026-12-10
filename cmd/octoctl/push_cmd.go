package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/trust"
)

type pushArgs struct {
	versionDir string
	remote     string
	base       string
	title      string
	body       string
	draft      bool
	dryRun     bool
}

func pushCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:      "push",
		Usage:     "Validate, verify immutability and signer, SSH-sign, push a publish branch, and open a PR",
		ArgsUsage: "<version-dir>",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Run all validation, immutability, and signer checks without committing or pushing",
			},
			&cli.StringFlag{
				Name:  "remote",
				Usage: "Git remote to verify immutability against, push the publish branch to, and open the PR on",
				Value: "origin",
			},
			&cli.StringFlag{
				Name:  "base",
				Usage: "PR target branch (default: remote HEAD)",
			},
			&cli.StringFlag{
				Name:  "title",
				Usage: "PR title (default: chore(charts): publish <version-dir>)",
			},
			&cli.StringFlag{
				Name:  "body",
				Usage: "PR body (default: validation summary)",
			},
			&cli.BoolFlag{
				Name:  "draft",
				Usage: "Open the PR as a draft",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() != 1 {
				return fmt.Errorf("usage: octoctl octo chart push [--dry-run] [--base <branch>] <version-dir|repo-dir>")
			}

			args := pushArgs{
				versionDir: resolvePath(eng.Cwd, cmd.Args().Get(0)),
				remote:     cmd.String("remote"),
				base:       cmd.String("base"),
				title:      cmd.String("title"),
				body:       cmd.String("body"),
				draft:      cmd.Bool("draft"),
				dryRun:     cmd.Bool("dry-run"),
			}
			if _, ok := parseTrailingVersion(args.versionDir); !ok {
				return runPushAll(ctx, eng, args)
			}
			return runPush(ctx, eng, args)
		},
	}
}

func runPush(ctx context.Context, eng *octo.Engine, args pushArgs) error {
	versionDir := args.versionDir
	remote := args.remote

	_, ok := parseTrailingVersion(versionDir)
	if !ok {
		return fmt.Errorf("%w: %s must end in <semver>/r<N>", git.ErrInvalidVersion, versionDir)
	}

	repoRoot := findChartRepoRoot(versionDir)
	if repoRoot == "" {
		return fmt.Errorf("no cue.mod/module.cue found above %s", versionDir)
	}

	// Git ops run at the git root with git-root-relative pathspecs; relDir
	// stays module-root-relative and is prefixed for pathspecs.
	gitRoot, err := gitShowToplevel(ctx, repoRoot)
	if err != nil {
		return fmt.Errorf("%s is not a Git repository: %w", repoRoot, err)
	}
	modPrefix, err := filepath.Rel(gitRoot, repoRoot)
	if err != nil {
		return err
	}
	modPrefix = filepath.ToSlash(modPrefix)
	if modPrefix == "." {
		modPrefix = ""
	}

	// Read the raw configured URL: `remote get-url` would apply url.insteadOf
	// rewrites meant for transport, not for forge resolution. A missing remote
	// is tolerated here (immutability falls back to git and finds nothing).
	remoteURL := ""
	urlOut, urlErr := git.Run(ctx, gitRoot, "config", "--get", "remote."+remote+".url")
	if urlErr == nil {
		remoteURL = strings.TrimSpace(string(urlOut))
	}

	// A vendor module root must declare the module path matching the repo's
	// host path (<host>/<owner>/<repo>/<modPrefix>); checked before any fetch
	// so a mismatch fails fast, also in --dry-run.
	if modPrefix != "" && remoteURL != "" {
		repoMod := readCueModulePath(repoRoot)
		host, ownerRepo := parseRepoFromGitURL(remoteURL)
		if host != "" && ownerRepo != "" {
			wantMod := host + "/" + ownerRepo + "/" + modPrefix
			if repoMod != wantMod {
				return fmt.Errorf("module path %q must be %q for the %s/ vendor layout", repoMod, wantMod, modPrefix)
			}
		}
	}

	relDir, err := filepath.Rel(repoRoot, versionDir)
	if err != nil {
		return err
	}
	relDir = filepath.ToSlash(relDir)
	gitPath := git.PrefixPath(modPrefix, relDir)

	err = validateChartDir(versionDir)
	if err != nil {
		return fmt.Errorf("validating CUE in %s: %w", versionDir, err)
	}

	expectedRef, err := expectedChartRef(versionDir)
	if err != nil {
		return err
	}
	err = validateChartExamples(ctx, eng, versionDir, expectedRef)
	if err != nil {
		return err
	}

	baseBranch := resolveMergeBaseBranch(ctx, gitRoot, remote, args.base, "")

	err = checkRemoteImmutability(ctx, gitRoot, remoteURL, remote, baseBranch, gitPath)
	if err != nil {
		return err
	}

	fingerprint, err := verifyLocalSigningKeyTrusted(ctx, repoRoot)
	if err != nil {
		return err
	}

	title := args.title
	if title == "" {
		title = fmt.Sprintf("chore(charts): publish %s", gitPath)
	}
	body := args.body
	if body == "" {
		body = fmt.Sprintf("Validated by `octoctl octo chart push`:\n\n- CUE package and examples valid\n- %s not present on %s/%s\n- commit signed by %s\n", gitPath, remote, baseBranch, fingerprint)
	}

	if args.dryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run ok: %s is valid, immutable on %s/%s, and signed by a trusted key; would push branch octo/%s and open a PR\n", gitPath, remote, baseBranch, gitPath)
		return err
	}

	// Commit in a temporary detached worktree so the user's branch and working
	// tree are never touched, then push the worktree HEAD to the publish branch.
	publishBranch := shared.PublishBranch(gitPath)

	tmpParent, err := os.MkdirTemp("", "octoctl-push-*")
	if err != nil {
		return fmt.Errorf("creating temp worktree dir: %w", err)
	}
	workDir := filepath.Join(tmpParent, "wt")
	defer func() {
		_, _ = git.Run(context.Background(), gitRoot, "worktree", "remove", "--force", workDir)
		_ = os.RemoveAll(tmpParent)
	}()

	_, err = git.Run(ctx, gitRoot, "worktree", "add", "--detach", workDir, "HEAD")
	if err != nil {
		return fmt.Errorf("creating temp worktree: %w", err)
	}

	// The worktree checks out HEAD only, so copy the (possibly uncommitted)
	// version dir in before staging.
	dest := filepath.Join(workDir, filepath.FromSlash(gitPath))
	err = os.MkdirAll(filepath.Dir(dest), 0o750)
	if err != nil {
		return fmt.Errorf("staging %s: %w", gitPath, err)
	}
	err = os.CopyFS(dest, os.DirFS(versionDir))
	if err != nil {
		return fmt.Errorf("staging %s: %w", gitPath, err)
	}

	_, err = git.Run(ctx, workDir, "add", "--", gitPath)
	if err != nil {
		return fmt.Errorf("staging %s: %w", gitPath, err)
	}

	msg := fmt.Sprintf("chore(charts): publish %s", gitPath)
	_, err = git.Run(ctx, workDir, "commit", "-S", "-m", msg)
	if err != nil {
		return fmt.Errorf("creating signed commit: %w", err)
	}

	_, err = git.Run(ctx, workDir, "push", "--force-with-lease", remote, "HEAD:refs/heads/"+publishBranch)
	if err != nil {
		return fmt.Errorf("pushing %s to %s: %w", publishBranch, remote, err)
	}

	_, err = openPublishPR(ctx, eng, remoteURL, publishBranch, baseBranch, gitPath, title, body, args.draft)
	if err != nil {
		return err
	}

	return maybeDeleteLocalChart(eng, versionDir, gitPath)
}

// maybeDeleteLocalChart asks on an interactive terminal whether to remove the
// pushed version dir locally after a successful publish. Piped stdin (CI)
// never prompts and keeps the chart.
func maybeDeleteLocalChart(eng *octo.Engine, versionDir string, gitPath string) error {
	if !isInteractive(eng) {
		return nil
	}

	ans, err := eng.PromptLine(fmt.Sprintf("Delete local chart %s? (y/N)", gitPath), "N")
	if err != nil {
		return err
	}
	if !strings.EqualFold(ans, "y") && !strings.EqualFold(ans, "yes") {
		_, err = fmt.Fprintf(eng.Out, "kept local %s\n", gitPath)
		return err
	}

	err = os.RemoveAll(versionDir)
	if err != nil {
		return fmt.Errorf("deleting local %s: %w", versionDir, err)
	}

	_, err = fmt.Fprintf(eng.Out, "deleted local %s\n", gitPath)
	return err
}

// openPublishPR opens (or finds) the PR for the publish branch via the forge.
// Remotes without a detectable forge are not an error: the branch is already
// pushed, so print a manual hint instead. Returns the PR number (0 when no
// forge was available).
func openPublishPR(ctx context.Context, eng *octo.Engine, remoteURL string, publishBranch string, baseBranch string, gitPath string, title string, body string, draft bool) (int, error) {
	target, err := git.ResolveForge(ctx, remoteURL, git.ForgeOpts{RequireAuth: true})
	if err != nil {
		if errors.Is(err, git.ErrNoForge) {
			_, hintErr := fmt.Fprintf(eng.Out, "pushed %s (no forge detected for %s; open a PR from it manually)\n", publishBranch, remoteURL)
			return 0, hintErr
		}
		return 0, err
	}

	pr, err := target.OpenPR(ctx, publishBranch, baseBranch, title, body, draft)
	if err != nil {
		return 0, err
	}

	_, err = fmt.Fprintf(eng.Out, "opened PR #%d: %s (%s -> %s)\n", pr.Number, pr.HTMLURL, gitPath, baseBranch)
	return pr.Number, err
}

// gitShowToplevel returns the absolute git root of the repository containing dir.
func gitShowToplevel(ctx context.Context, dir string) (string, error) {
	out, err := git.Run(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// checkRemoteImmutability rejects a version dir that already exists on the
// remote base branch. When the remote maps to a forge, the check goes through
// the forge contents API; otherwise it falls back to git fetch + ls-tree.
func checkRemoteImmutability(ctx context.Context, repoRoot string, remoteURL string, remote string, branch string, relDir string) error {
	if remoteURL == "" {
		return nil // no remote configured: nothing to check against
	}

	// The forge check is best-effort for reads: on any forge error (e.g. a
	// rejected API token in CI) fall through to the git fetch + ls-tree check,
	// which uses the same remote via git credentials.
	target, err := git.ResolveForge(ctx, remoteURL, git.ForgeOpts{RequireAuth: false})
	if err == nil {
		exists, checkErr := target.PathExistsOnBranch(ctx, branch, relDir)
		if checkErr == nil {
			if exists {
				return fmt.Errorf("%w: %s already exists on %s/%s (use `octoctl octo chart version` to bump revision)",
					errAlreadyPublished, relDir, remote, branch)
			}
			return nil
		}
	}

	_, err = git.Run(ctx, repoRoot, "fetch", "--no-tags", remote)
	if err != nil {
		return fmt.Errorf("fetching remote %s: %w", remote, err)
	}

	remoteRef := fmt.Sprintf("refs/remotes/%s/%s", remote, branch)
	if !gitCommandSucceeds(ctx, repoRoot, "rev-parse", "--verify", remoteRef) {
		return nil
	}

	out, err := git.Run(ctx, repoRoot, "ls-tree", remoteRef, "--", relDir)
	if err != nil {
		return fmt.Errorf("checking immutability on %s: %w", remoteRef, err)
	}
	if len(bytes.TrimSpace(out)) > 0 {
		return fmt.Errorf("%w: %s already exists on %s/%s (use `octoctl octo chart version` to bump revision)",
			errAlreadyPublished, relDir, remote, branch)
	}

	return nil
}

func gitCommandSucceeds(ctx context.Context, dir string, args ...string) bool {
	_, err := git.Run(ctx, dir, args...)
	return err == nil
}

func verifyLocalSigningKeyTrusted(ctx context.Context, repoRoot string) (string, error) {
	repoSigners, err := trust.LoadSigners(filepath.Join(repoRoot, shared.SignersDir))
	if err != nil {
		return "", err
	}
	if len(repoSigners) == 0 {
		return "", fmt.Errorf("%w in %s/signers", trust.ErrNoSigners, repoRoot)
	}

	return verifyLocalSigningKey(ctx, repoRoot, repoSigners)
}

func verifyLocalSigningKey(ctx context.Context, repoDir string, trusted []trust.Signer) (string, error) {
	format := gitConfigValue(ctx, repoDir, "gpg.format")
	if format != "ssh" {
		return "", fmt.Errorf("git gpg.format must be \"ssh\" (got %q)", format)
	}

	signingKey := gitConfigValue(ctx, repoDir, "user.signingkey")
	pubLine, err := resolveSigningPublicKey(signingKey)
	if err != nil {
		return "", err
	}

	localSigner, err := trust.ParseSigner("local.pub", []byte(pubLine))
	if err != nil {
		return "", err
	}

	for _, s := range trusted {
		if s.Fingerprint == localSigner.Fingerprint {
			if s.Revoked() {
				return "", fmt.Errorf("%w: local signing key %s is revoked", trust.ErrRevokedSigner, localSigner.Fingerprint)
			}
			return localSigner.Fingerprint, nil
		}
	}

	return "", fmt.Errorf("%w: local signing key %s is not listed in signers/", trust.ErrUntrustedSigner, localSigner.Fingerprint)
}

// pushBucket is one partition of the pending changes: the repo-wide bucket
// ("global") or one app bucket ("app:<name>").
type pushBucket struct {
	name   string   // "global" or "app:<name>"
	app    string   // app name for app buckets, "" for global
	paths  []string // git-root-relative changed paths
	branch string   // publish branch
	title  string
}

// runPushAll runs the partitioned monorepo push over all pending changes under
// dir (whole repo when dir is the module root): one signed commit, branch, and
// PR for the repo-wide bucket (pushed first), then one per changed app.
func runPushAll(ctx context.Context, eng *octo.Engine, args pushArgs) error {
	dir := args.versionDir
	remote := args.remote

	repoRoot := findChartRepoRoot(dir)
	if repoRoot == "" {
		return fmt.Errorf("no cue.mod/module.cue found above %s", dir)
	}
	gitRoot, err := gitShowToplevel(ctx, repoRoot)
	if err != nil {
		return fmt.Errorf("%s is not a Git repository: %w", repoRoot, err)
	}
	modPrefix, err := filepath.Rel(gitRoot, repoRoot)
	if err != nil {
		return err
	}
	modPrefix = filepath.ToSlash(modPrefix)
	if modPrefix == "." {
		modPrefix = ""
	}
	if modPrefix != "" {
		return fmt.Errorf("partitioned push is monorepo-only; %s is a vendor module root (%s/)", repoRoot, modPrefix)
	}

	remoteURL := ""
	urlOut, urlErr := git.Run(ctx, gitRoot, "config", "--get", "remote."+remote+".url")
	if urlErr == nil {
		remoteURL = strings.TrimSpace(string(urlOut))
	}

	if remoteURL != "" {
		_, err = git.Run(ctx, gitRoot, "fetch", "--no-tags", remote)
		if err != nil {
			return fmt.Errorf("fetching remote %s: %w", remote, err)
		}
	}
	baseBranch := resolveMergeBaseBranch(ctx, gitRoot, remote, args.base, "")

	scope, err := filepath.Rel(gitRoot, dir)
	if err != nil {
		return err
	}
	scope = filepath.ToSlash(scope)
	if scope == "." {
		scope = ""
	}

	if remoteURL != "" {
		baseRef := fmt.Sprintf("refs/remotes/%s/%s", remote, baseBranch)
		if !gitCommandSucceeds(ctx, gitRoot, "rev-parse", "--verify", baseRef) {
			return fmt.Errorf("cannot resolve remote base %s on %s after fetch (branch %q missing on the remote?)", baseRef, remote, baseBranch)
		}
	}

	changed := pendingChanges(ctx, gitRoot, remote, remoteURL, baseBranch)
	changed = filterUnderScope(changed, scope)
	buckets, err := partitionChanges(changed)
	if err != nil {
		return err
	}
	if len(buckets) == 0 {
		_, err = fmt.Fprintf(eng.Out, "no changes under %s relative to %s/%s\n", dir, remote, baseBranch)
		return err
	}

	// Validation before anything is committed or pushed: module-wide vet,
	// every chart version on disk, signer trust, and per-app immutability.
	err = render.VetModule(repoRoot)
	if err != nil {
		return fmt.Errorf("vetting module %s: %w", repoRoot, err)
	}
	versionDirs, err := chartVersionDirs(repoRoot)
	if err != nil {
		return err
	}
	for _, verDir := range versionDirs {
		err = validateChartDir(verDir)
		if err != nil {
			return fmt.Errorf("validating %s: %w", verDir, err)
		}
	}
	fingerprint, err := verifyLocalSigningKeyTrusted(ctx, repoRoot)
	if err != nil {
		return err
	}
	for _, b := range buckets {
		if b.app == "" {
			continue
		}
		checked := map[string]struct{}{}
		for _, p := range b.paths {
			_, chartDir, ver, ok := git.ParseChartPath(p)
			if !ok || ver.Revision < 1 {
				continue
			}
			relDir := chartDir + "/" + ver.String()
			if _, done := checked[relDir]; done {
				continue
			}
			checked[relDir] = struct{}{}
			err = checkRemoteImmutabilityAddition(ctx, gitRoot, remoteURL, remote, baseBranch, relDir)
			if err != nil {
				return err
			}
		}
	}

	for _, b := range buckets {
		_, _ = fmt.Fprintf(eng.Out, "bucket %s: branch %s (%d paths)\n", b.name, b.branch, len(b.paths))
	}

	if args.dryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run ok: module vets clean, %d chart versions valid, signer %s trusted; would push %d branch(es) and open PRs\n",
			len(versionDirs), fingerprint, len(buckets))
		return err
	}

	// Global bucket first so app PRs can reference its number.
	globalPR := 0
	ordered := slices.Clone(buckets)
	slices.SortStableFunc(ordered, func(a, b pushBucket) int {
		if (a.app == "") != (b.app == "") {
			if a.app == "" {
				return -1
			}
			return 1
		}
		return strings.Compare(a.app, b.app)
	})
	for _, b := range ordered {
		prNum, err := pushBucketFlow(ctx, eng, gitRoot, remote, remoteURL, baseBranch, b, globalPR, args.draft)
		if err != nil {
			return err
		}
		if b.app == "" {
			globalPR = prNum
		}
	}
	return nil
}

// pendingChanges returns the git-root-relative union of committed-unpushed,
// uncommitted, and untracked paths relative to the remote base (HEAD when no
// remote is configured). Callers must ensure the remote base resolves when a
// remote is configured - see runPushAll.
func pendingChanges(ctx context.Context, gitRoot string, remote string, remoteURL string, baseBranch string) []string {
	base := "HEAD"
	if remoteURL != "" {
		base = fmt.Sprintf("refs/remotes/%s/%s", remote, baseBranch)
	}

	set := map[string]struct{}{}
	collect := func(args ...string) {
		out, err := git.Run(ctx, gitRoot, args...)
		if err != nil {
			return
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if line != "" {
				set[line] = struct{}{}
			}
		}
	}
	collect("diff", "--name-only", base+"...HEAD")
	collect("diff", "--name-only", base)
	collect("ls-files", "--others", "--exclude-standard")

	return slices.Sorted(maps.Keys(set))
}

// filterUnderScope keeps only paths under scope ("" keeps everything).
func filterUnderScope(paths []string, scope string) []string {
	if scope == "" {
		return paths
	}
	var out []string
	for _, p := range paths {
		if p == scope || strings.HasPrefix(p, scope+"/") {
			out = append(out, p)
		}
	}
	return out
}

// partitionChanges splits git-root-relative paths into the repo-wide bucket and
// one bucket per app under apps/. A path directly under apps/ (not inside an
// app dir) lands in the global bucket.
func partitionChanges(paths []string) ([]pushBucket, error) {
	byName := map[string]*pushBucket{}
	var order []string
	get := func(name string, app string) *pushBucket {
		b, ok := byName[name]
		if !ok {
			b = &pushBucket{name: name, app: app}
			byName[name] = b
			order = append(order, name)
		}
		return b
	}

	for _, p := range paths {
		parts := strings.SplitN(p, "/", 3)
		if len(parts) == 3 && parts[0] == shared.AppsDir {
			b := get("app:"+parts[1], parts[1])
			b.paths = append(b.paths, p)
			continue
		}
		b := get("global", "")
		b.paths = append(b.paths, p)
	}

	buckets := make([]pushBucket, 0, len(order))
	for _, name := range order {
		b := byName[name]
		branch, title, err := bucketBranchAndTitle(b)
		if err != nil {
			return nil, err
		}
		b.branch, b.title = branch, title
		buckets = append(buckets, *b)
	}
	return buckets, nil
}

// bucketBranchAndTitle picks the publish branch and commit/PR title for a
// bucket: apps keep the full-version form octo/apps/<name>/<semver>/r<N> (the
// highest changed version dir, or just apps/<name> when no version dir
// changed); the repo-wide bucket gets a fresh octo/<8-hex> branch.
func bucketBranchAndTitle(b *pushBucket) (string, string, error) {
	if b.app == "" {
		h, err := randomHex(4)
		if err != nil {
			return "", "", err
		}
		return shared.PublishBranchPrefix + h, "chore(charts): repo-wide changes", nil
	}
	best := ""
	for _, p := range b.paths {
		_, chartDir, ver, ok := git.ParseChartPath(p)
		if !ok || ver.Revision < 1 {
			continue
		}
		verPath := chartDir + "/" + ver.String()
		if best == "" || git.CompareVersion(verOf(verPath), verOf(best)) > 0 {
			best = verPath
		}
	}
	gitPath := shared.AppsDir + "/" + b.app
	if best != "" {
		gitPath = best
	}
	return shared.PublishBranch(gitPath), "chore(charts): publish " + gitPath, nil
}

func verOf(verPath string) git.Version {
	_, _, ver, ok := git.ParseChartPath(verPath)
	if !ok {
		return git.Version{}
	}
	return ver
}

// randomHex returns n random bytes as hex (2n chars). A crypto/rand failure is
// surfaced as an error: the random name exists to avoid collisions between
// pushers, so a predictable fallback would defeat it.
func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("reading random bytes for branch name: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// checkRemoteImmutabilityAddition rejects an added app release path that
// already exists on the remote base branch. Deletions are allowed.
func checkRemoteImmutabilityAddition(ctx context.Context, repoRoot string, remoteURL string, remote string, branch string, gitPath string) error {
	_, statErr := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(gitPath)))
	if errors.Is(statErr, os.ErrNotExist) {
		// Deleted locally: removal PRs are allowed, immutability covers additions only.
		return nil
	}
	if statErr != nil {
		return statErr
	}
	return checkRemoteImmutability(ctx, repoRoot, remoteURL, remote, branch, gitPath)
}

// pushBucketFlow stages the bucket's working-tree state in a temp detached
// worktree, commits it signed, pushes the publish branch, and opens the PR.
func pushBucketFlow(ctx context.Context, eng *octo.Engine, gitRoot string, remote string, remoteURL string, baseBranch string, b pushBucket, globalPR int, draft bool) (int, error) {
	tmpParent, err := os.MkdirTemp("", "octoctl-push-*")
	if err != nil {
		return 0, fmt.Errorf("creating temp worktree dir: %w", err)
	}
	workDir := filepath.Join(tmpParent, "wt")
	defer func() {
		_, _ = git.Run(context.Background(), gitRoot, "worktree", "remove", "--force", workDir)
		_ = os.RemoveAll(tmpParent)
	}()

	_, err = git.Run(ctx, gitRoot, "worktree", "add", "--detach", workDir, "HEAD")
	if err != nil {
		return 0, fmt.Errorf("creating temp worktree: %w", err)
	}

	err = stagePaths(workDir, gitRoot, b.paths)
	if err != nil {
		return 0, err
	}

	_, err = git.Run(ctx, workDir, "add", "-A", "--", ".")
	if err != nil {
		return 0, fmt.Errorf("staging %s: %w", b.name, err)
	}

	_, err = git.Run(ctx, workDir, "commit", "-S", "-m", b.title)
	if err != nil {
		return 0, fmt.Errorf("creating signed commit for %s: %w", b.name, err)
	}

	_, err = git.Run(ctx, workDir, "push", "--force-with-lease", remote, "HEAD:refs/heads/"+b.branch)
	if err != nil {
		return 0, fmt.Errorf("pushing %s to %s: %w", b.branch, remote, err)
	}

	body := "Changed paths:\n\n"
	for _, p := range b.paths {
		body += "- " + p + "\n"
	}
	body += "\nValidated by `octoctl octo chart push` (module-wide CUE vet, chart validation).\n"
	if b.app != "" && globalPR > 0 {
		body += fmt.Sprintf("\n> Note: this PR might depend on #%d (repository-global changes).\n", globalPR)
	}

	return openPublishPR(ctx, eng, remoteURL, b.branch, baseBranch, strings.Join(b.paths, ", "), b.title, body, draft)
}

// stagePaths materializes the working-tree state of paths into workDir: files
// present in the source tree are copied, paths deleted locally are removed.
func stagePaths(workDir string, srcRoot string, paths []string) error {
	for _, p := range paths {
		src := filepath.Join(srcRoot, filepath.FromSlash(p))
		dst := filepath.Join(workDir, filepath.FromSlash(p))
		info, err := os.Stat(src)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if rmErr := os.RemoveAll(dst); rmErr != nil {
					return fmt.Errorf("removing deleted %s: %w", p, rmErr)
				}
				continue
			}
			return err
		}
		if info.IsDir() {
			continue
		}
		err = os.MkdirAll(filepath.Dir(dst), 0o750)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return fmt.Errorf("reading %s: %w", p, err)
		}
		err = os.WriteFile(dst, data, info.Mode().Perm()) //nolint:gosec // paths come from git diff output, confined to the worktree
		if err != nil {
			return fmt.Errorf("writing %s: %w", p, err)
		}
	}
	return nil
}
