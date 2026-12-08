package main

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/trust"
)

func pushCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:      "push",
		Usage:     "Validate, verify immutability and signer, SSH-sign, and push a chart version",
		ArgsUsage: "<version-dir>",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Run all validation, immutability, and signer checks without committing or pushing",
			},
			&cli.StringFlag{
				Name:  "remote",
				Usage: "Git remote to verify immutability against and push to",
				Value: "origin",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() != 1 {
				return fmt.Errorf("usage: octoctl octo chart push [--dry-run] <version-dir>")
			}

			versionDir := resolvePath(eng.Cwd, cmd.Args().Get(0))
			return runPush(ctx, eng, versionDir, cmd.String("remote"), cmd.Bool("dry-run"))
		},
	}
}

func runPush(ctx context.Context, eng *octo.Engine, versionDir string, remote string, dryRun bool) error {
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

	// A vendor module root must declare the module path matching the repo's
	// host path (<host>/<owner>/<repo>/<modPrefix>); checked before any fetch
	// so a mismatch fails fast, also in --dry-run.
	if modPrefix != "" {
		repoMod := readCueModulePath(repoRoot)
		urlOut, urlErr := runGitCLI(ctx, gitRoot, "remote", "get-url", remote)
		if urlErr == nil {
			host, ownerRepo := parseRepoFromGitURL(strings.TrimSpace(string(urlOut)))
			if host != "" && ownerRepo != "" {
				wantMod := host + "/" + ownerRepo + "/" + modPrefix
				if repoMod != wantMod {
					return fmt.Errorf("module path %q must be %q for the %s/ vendor layout", repoMod, wantMod, modPrefix)
				}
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

	err = checkRemoteImmutability(ctx, gitRoot, remote, gitPath)
	if err != nil {
		return err
	}

	_, err = verifyLocalSigningKeyTrusted(ctx, repoRoot)
	if err != nil {
		return err
	}

	if dryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run ok: %s is valid, immutable, and signed by a trusted key\n", gitPath)
		return err
	}

	_, err = runGitCLI(ctx, gitRoot, "add", "--", gitPath)
	if err != nil {
		return fmt.Errorf("staging %s: %w", gitPath, err)
	}

	msg := fmt.Sprintf("chore(charts): publish %s", gitPath)
	_, err = runGitCLI(ctx, gitRoot, "commit", "-S", "-m", msg)
	if err != nil {
		return fmt.Errorf("creating signed commit: %w", err)
	}

	_, err = runGitCLI(ctx, gitRoot, "push", remote, "HEAD")
	if err != nil {
		return fmt.Errorf("pushing to %s: %w", remote, err)
	}

	_, err = fmt.Fprintf(eng.Out, "published %s to %s\n", gitPath, remote)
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

func checkRemoteImmutability(ctx context.Context, repoRoot string, remote string, relDir string) error {
	if !gitCommandSucceeds(ctx, repoRoot, "remote", "get-url", remote) {
		return nil
	}

	_, err := runGitCLI(ctx, repoRoot, "fetch", "--no-tags", remote)
	if err != nil {
		return fmt.Errorf("fetching remote %s: %w", remote, err)
	}

	branchOut, branchErr := runGitCLI(ctx, repoRoot, "symbolic-ref", "--short", "HEAD")
	if branchErr != nil {
		return nil //nolint:nilerr // detached HEAD has no remote tracking branch to check
	}
	branch := strings.TrimSpace(string(branchOut))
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
