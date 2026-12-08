package trust

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// RepoVerification summarizes a whole-repository verification: every commit
// reachable from every ref verified against the signer set active at that commit.
type RepoVerification struct {
	Commits int
	Refs    int
	// Signers is the signer set active at the newest commit processed.
	Signers []Signer
}

// VerifyRepoAll verifies every commit reachable from every ref (branches,
// remote-tracking refs, tags) in repoDir. Commits are processed oldest-first
// in topo order; the active signer set is cached and reloaded only on commits
// that touch signers/. Each commit is checked with the revocation-cutoff rules
// of verifyCommit (requireActive=false). All failures are collected with
// errors.Join, each naming the commit SHA. modPrefix is the repo's module-root
// prefix ("" or "octo"/".octo").
func VerifyRepoAll(ctx context.Context, repoDir string, modPrefix string) (RepoVerification, error) {
	refsOut, err := runGit(ctx, repoDir, "for-each-ref", "--format=%(refname)", "refs/heads", "refs/remotes", "refs/tags")
	if err != nil {
		return RepoVerification{}, fmt.Errorf("listing refs: %w", err)
	}
	refs := 0
	for _, line := range strings.Split(strings.TrimSpace(string(refsOut)), "\n") {
		if line != "" && line != "refs/remotes/origin/HEAD" {
			refs++
		}
	}
	if refs == 0 {
		return RepoVerification{}, fmt.Errorf("%w: repo has no refs", ErrNoSigners)
	}

	commitsOut, err := runGit(ctx, repoDir, "rev-list", "--all", "--topo-order", "--reverse")
	if err != nil {
		return RepoVerification{}, fmt.Errorf("listing commits: %w", err)
	}
	var commits []string
	for _, line := range strings.Split(strings.TrimSpace(string(commitsOut)), "\n") {
		if line != "" {
			commits = append(commits, line)
		}
	}
	if len(commits) == 0 {
		return RepoVerification{}, fmt.Errorf("%w: repo has no commits", ErrNoSigners)
	}

	signersOut, err := runGit(ctx, repoDir, "rev-list", "--all", "--topo-order", "--reverse", "--", signersPath(modPrefix))
	if err != nil {
		return RepoVerification{}, fmt.Errorf("walking signers history: %w", err)
	}
	signersCommits := make(map[string]struct{})
	for _, line := range strings.Split(strings.TrimSpace(string(signersOut)), "\n") {
		if line != "" {
			signersCommits[line] = struct{}{}
		}
	}

	active, err := LoadSignersFromGitTree(ctx, repoDir, commits[0], modPrefix)
	if err != nil {
		return RepoVerification{}, err
	}
	if len(active) == 0 {
		return RepoVerification{}, fmt.Errorf("%w: first commit %s has an empty signers/", ErrNoSigners, commits[0])
	}

	var errs []error
	for _, sha := range commits {
		_, err = verifyCommit(ctx, repoDir, sha, active, false, modPrefix)
		if err != nil {
			errs = append(errs, err)
		}

		if _, touchedSigners := signersCommits[sha]; touchedSigners {
			updated, loadErr := LoadSignersFromGitTree(ctx, repoDir, sha, modPrefix)
			if loadErr != nil {
				return RepoVerification{}, loadErr
			}
			if len(updated) == 0 {
				return RepoVerification{}, fmt.Errorf("%w: commit %s emptied signers/", ErrNoSigners, sha)
			}
			active = updated
		}
	}

	return RepoVerification{
		Commits: len(commits),
		Refs:    refs,
		Signers: active,
	}, errors.Join(errs...)
}
