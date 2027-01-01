package shared

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	octogit "github.com/octocompose/octo/git"
)

// VerifyDeployment verifies the deployment repository at cwd from genesis to
// HEAD against its own signing/ store.
func VerifyDeployment(ctx context.Context, cwd string) error {
	root, err := DeploymentRepoRoot(cwd)
	if err != nil {
		return err
	}
	return verifyDeploymentAt(ctx, root)
}

// VerifyDeploymentHead verifies only the last commit of the deployment at cwd,
// in constant time, and reports false for a plain project. Older commits, and a
// signing/ deleted before the last commit, are left to VerifyDeployment.
func VerifyDeploymentHead(ctx context.Context, cwd string) (bool, error) {
	_, err := os.Lstat(filepath.Join(cwd, SigningDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	signed := err == nil

	root, err := DeploymentRepoRoot(cwd)
	if err != nil {
		if signed {
			return true, err
		}
		return false, ctx.Err()
	}
	for _, rev := range []string{"HEAD", "HEAD~1"} {
		if !signed {
			// Either commit may not exist, which makes this a plain project.
			signed, _ = octogit.PathExists(ctx, root, rev, SigningDir)
		}
	}
	if !signed {
		return false, ctx.Err()
	}

	_, err = octogit.VerifyCommit(ctx, octogit.Config{Dir: root}, "HEAD")
	if err != nil {
		return true, fmt.Errorf("verifying deployment repository %s: %w", root, err)
	}

	return true, nil
}

// SignedDeployment reports whether cwd is a deployment with a signed history.
// Deleting signing/, committed or not, does not turn one into a plain project.
func SignedDeployment(ctx context.Context, cwd string) (bool, error) {
	_, err := os.Lstat(filepath.Join(cwd, SigningDir))
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}

	root, err := DeploymentRepoRoot(cwd)
	if err != nil || !octogit.HasCommit(ctx, root, "HEAD") {
		// No repository of its own, or one without commits: a plain project.
		return false, ctx.Err()
	}
	signed, err := octogit.PathExists(ctx, root, "HEAD", SigningDir)
	if err != nil || signed {
		return signed, err
	}
	commits, err := octogit.RevList(ctx, root, octogit.RevListOptions{From: "HEAD", FirstParent: true})
	if err != nil {
		// A shallow clone has no first commit to look at. A deployment never
		// verifies in one, so this can only be a plain project.
		return false, ctx.Err()
	}

	return octogit.PathExists(ctx, root, commits[len(commits)-1], SigningDir)
}

// CommitDeployment creates a signed commit of paths (slash-separated, relative
// to cwd) on top of a verified chain, returning false when they did not
// change. Other edits in the tree are the user's and stay uncommitted. The
// invoking user's signing key must be an active key in the deployment's
// signing/ store; a commit that fails verification is undone, its files kept.
func CommitDeployment(ctx context.Context, cwd string, msg string, paths ...string) (bool, error) {
	root, err := DeploymentRepoRoot(cwd)
	if err != nil {
		return false, err
	}

	err = verifyDeploymentAt(ctx, root)
	if err != nil {
		return false, err
	}

	fingerprint, err := octogit.SignerFingerprint(root)
	if err != nil {
		return false, err
	}
	cfg := octogit.Config{Dir: root}
	keys, err := octogit.LoadKeys(ctx, cfg, "HEAD")
	if err != nil {
		return false, fmt.Errorf("loading deployment signers: %w", err)
	}
	active := false
	for _, k := range keys {
		if k.Fingerprint == fingerprint && (k.Role == "signer" || k.Role == "maintainer") && !k.Revoked(time.Now()) {
			active = true
			break
		}
	}
	if !active {
		return false, fmt.Errorf("signing key %s is not an active deployment signer; a maintainer adds it with: octoctl octo trust add <key>", fingerprint)
	}

	oldHead, err := octogit.ResolveRevision(ctx, root, "HEAD")
	if err != nil {
		return false, err
	}
	pin, err := octogit.LoadPinHash(ctx, cfg, oldHead)
	if err != nil {
		return false, err
	}
	sha, err := octogit.CommitPathsSigned(ctx, root, msg, paths...)
	if err != nil {
		return false, fmt.Errorf("committing deployment change: %w", err)
	}
	if sha == "" {
		return false, nil
	}
	verifyCfg := octogit.Config{Dir: root, Pin: pin}
	_, err = octogit.Verify(ctx, verifyCfg, oldHead, sha)
	if err != nil {
		resetErr := octogit.ResetKeepWorktree(ctx, root, oldHead)
		return false, errors.Join(fmt.Errorf("new commit failed verification and was undone, HEAD is back at %s; the change is left uncommitted in %s: %w", ShortRev(oldHead), strings.Join(paths, ", "), err), resetErr)
	}
	return true, nil
}

func verifyDeploymentAt(ctx context.Context, root string) error {
	_, err := octogit.Verify(ctx, octogit.Config{Dir: root}, "", "HEAD")
	if err != nil {
		return fmt.Errorf("verifying deployment repository %s: %w", root, err)
	}
	return nil
}

// DeploymentRepoRoot returns cwd when it is the root of its own git repository.
func DeploymentRepoRoot(cwd string) (string, error) {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	root, err := octogit.ShowToplevel(abs)
	if err != nil {
		return "", fmt.Errorf("%s is not a git repository; deployments are git repositories from day 0, re-create it with: octoctl octo init <chart-ref> [dir]", abs)
	}
	if filepath.Clean(root) != filepath.Clean(abs) {
		return "", fmt.Errorf("%s is inside the git repository %s; a deployment must be its own repository root", abs, root)
	}
	return abs, nil
}
