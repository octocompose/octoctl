package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/forge"
	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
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
				return fmt.Errorf("usage: octoctl octo chart push [--dry-run] [--base <branch>] <version-dir>")
			}

			return runPush(ctx, eng, pushArgs{
				versionDir: resolvePath(eng.Cwd, cmd.Args().Get(0)),
				remote:     cmd.String("remote"),
				base:       cmd.String("base"),
				title:      cmd.String("title"),
				body:       cmd.String("body"),
				draft:      cmd.Bool("draft"),
				dryRun:     cmd.Bool("dry-run"),
			})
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
	urlOut, urlErr := runGitCLI(ctx, gitRoot, "config", "--get", "remote."+remote+".url")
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
	publishBranch := "octo/" + gitPath

	tmpParent, err := os.MkdirTemp("", "octoctl-push-*")
	if err != nil {
		return fmt.Errorf("creating temp worktree dir: %w", err)
	}
	workDir := filepath.Join(tmpParent, "wt")
	defer func() {
		_, _ = runGitCLI(context.Background(), gitRoot, "worktree", "remove", "--force", workDir)
		_ = os.RemoveAll(tmpParent)
	}()

	_, err = runGitCLI(ctx, gitRoot, "worktree", "add", "--detach", workDir, "HEAD")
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

	_, err = runGitCLI(ctx, workDir, "add", "--", gitPath)
	if err != nil {
		return fmt.Errorf("staging %s: %w", gitPath, err)
	}

	msg := fmt.Sprintf("chore(charts): publish %s", gitPath)
	_, err = runGitCLI(ctx, workDir, "commit", "-S", "-m", msg)
	if err != nil {
		return fmt.Errorf("creating signed commit: %w", err)
	}

	_, err = runGitCLI(ctx, workDir, "push", "--force-with-lease", remote, "HEAD:refs/heads/"+publishBranch)
	if err != nil {
		return fmt.Errorf("pushing %s to %s: %w", publishBranch, remote, err)
	}

	err = openPublishPR(ctx, eng, remoteURL, publishBranch, baseBranch, gitPath, title, body, args.draft)
	if err != nil {
		return err
	}

	return maybeDeleteLocalChart(eng, versionDir, gitPath)
}

// maybeDeleteLocalChart asks on an interactive terminal whether to remove the
// pushed version dir locally after a successful publish. Piped stdin (CI)
// never prompts and keeps the chart.
func maybeDeleteLocalChart(eng *octo.Engine, versionDir string, gitPath string) error {
	interactive := true
	if f, ok := eng.In.(*os.File); ok {
		if fi, statErr := f.Stat(); statErr == nil && fi.Mode()&os.ModeCharDevice == 0 {
			interactive = false
		}
	}
	if !interactive {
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
// pushed, so print a manual hint instead.
func openPublishPR(ctx context.Context, eng *octo.Engine, remoteURL string, publishBranch string, baseBranch string, gitPath string, title string, body string, draft bool) error {
	target, err := forge.Resolve(ctx, remoteURL, forge.ResolveOpts{RequireAuth: true})
	if err != nil {
		if errors.Is(err, forge.ErrNoForge) {
			_, hintErr := fmt.Fprintf(eng.Out, "pushed %s (no forge detected for %s; open a PR from it manually)\n", publishBranch, remoteURL)
			return hintErr
		}
		return err
	}

	pr, err := target.OpenPR(ctx, publishBranch, baseBranch, title, body, draft)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(eng.Out, "opened PR #%d: %s (%s -> %s)\n", pr.Number, pr.HTMLURL, gitPath, baseBranch)
	return err
}

// gitShowToplevel returns the absolute git root of the repository containing dir.
func gitShowToplevel(ctx context.Context, dir string) (string, error) {
	out, err := runGitCLI(ctx, dir, "rev-parse", "--show-toplevel")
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
	if target, err := forge.Resolve(ctx, remoteURL, forge.ResolveOpts{RequireAuth: false}); err == nil {
		exists, checkErr := target.PathExistsOnBranch(ctx, branch, relDir)
		if checkErr == nil {
			if exists {
				return fmt.Errorf("%w: %s already exists on %s/%s (use `octoctl octo chart version` to bump revision)",
					errAlreadyPublished, relDir, remote, branch)
			}
			return nil
		}
	}

	_, err := runGitCLI(ctx, repoRoot, "fetch", "--no-tags", remote)
	if err != nil {
		return fmt.Errorf("fetching remote %s: %w", remote, err)
	}

	remoteRef := fmt.Sprintf("refs/remotes/%s/%s", remote, branch)
	if !gitCommandSucceeds(ctx, repoRoot, "rev-parse", "--verify", remoteRef) {
		return nil
	}

	out, err := runGitCLI(ctx, repoRoot, "ls-tree", remoteRef, "--", relDir)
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
	_, err := runGitCLI(ctx, dir, args...)
	return err == nil
}

func verifyLocalSigningKeyTrusted(ctx context.Context, repoRoot string) (string, error) {
	repoSigners, err := trust.LoadSigners(filepath.Join(repoRoot, "signers"))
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

func runGitCLI(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // executes git CLI
	cmd.Dir = dir

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		// Deliberately drop *exec.ExitError so git failures exit octoctl with 1
		// instead of leaking git's exit code (engine pass-through keeps its own).
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
		}
		errStr := err.Error()
		return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), errStr)
	}

	return stdout.Bytes(), nil
}
