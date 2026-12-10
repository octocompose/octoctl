package trust

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/shared"
)

type handoffRecord struct {
	sha           string
	fingerprint   string
	committerTime time.Time
}

// VerifyRepoAt verifies rev and every first-parent signers/ handoff commit leading to it. modPrefix is the repo's module-root prefix ("" or "octo"/".octo").
func VerifyRepoAt(ctx context.Context, repoDir string, rev string, modPrefix string) (VerifiedCommit, []Signer, error) {
	// Do not pass --max-count=1 with --reverse: git applies --max-count before reversing,
	// which would pick the newest signers/ commit instead of the earliest anchor.
	out, err := git.Run(ctx, repoDir, "rev-list", "--first-parent", "--reverse", rev, "--", shared.PrefixPath(modPrefix, shared.SignersDir))
	if err != nil {
		return VerifiedCommit{}, nil, fmt.Errorf("walking signers history: %w", err)
	}

	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if first == "" {
		return VerifiedCommit{}, nil, ErrNoSigners
	}

	anchor, err := LoadSignersFromGitTree(ctx, repoDir, first, modPrefix)
	if err != nil {
		return VerifiedCommit{}, nil, err
	}
	if !hasActiveSigner(anchor) {
		return VerifiedCommit{}, nil, fmt.Errorf("%w: commit %s has no active signers", ErrNoSigners, first)
	}

	anchorVerified, err := verifyActiveCommit(ctx, repoDir, first, anchor, modPrefix)
	if err != nil {
		return VerifiedCommit{}, nil, fmt.Errorf("chain-of-trust anchor %s: %w", first, err)
	}
	if first == rev {
		return anchorVerified, anchor, nil
	}

	verified, finalSigners, err := VerifyChain(ctx, repoDir, first, rev, anchor, modPrefix)
	if err != nil {
		return VerifiedCommit{}, nil, err
	}

	// Retroactively check the anchor commit against final revocations.
	finalRevoked := revocationMap(finalSigners)
	until, exists := finalRevoked[anchorVerified.Fingerprint]
	if exists && !until.IsZero() && anchorVerified.CommitterTime.After(until) {
		return VerifiedCommit{}, nil, fmt.Errorf("%w: signers handoff %s signed by %s at %s exceeds revocation cutoff %s",
			ErrRevokedSigner, first, anchorVerified.Fingerprint, anchorVerified.CommitterTime.Format(time.RFC3339), until.Format(time.RFC3339))
	}

	return verified, finalSigners, nil
}

// VerifyChain walks oldRev..newRev verifying fast-forward ancestry, signers/ transitions, and final newRev. modPrefix is the repo's module-root prefix ("" or "octo"/".octo").
func VerifyChain(ctx context.Context, repoDir string, oldRev string, newRev string, trusted []Signer, modPrefix string) (VerifiedCommit, []Signer, error) {
	if len(trusted) == 0 {
		return VerifiedCommit{}, nil, ErrNoSigners
	}

	active := trusted
	var handoffs []handoffRecord

	if oldRev != "" && oldRev != newRev {
		ancCmd := exec.CommandContext(ctx, "git", "merge-base", "--is-ancestor", oldRev, newRev) //nolint:gosec // executes git CLI
		ancCmd.Dir = repoDir
		err := ancCmd.Run()
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
				return VerifiedCommit{}, nil, fmt.Errorf("%w: %s is not an ancestor of %s", ErrHistoryRewritten, oldRev, newRev)
			}
			return VerifiedCommit{}, nil, fmt.Errorf("checking ancestry %s..%s: %s", oldRev, newRev, err.Error())
		}

		out, err := git.Run(ctx, repoDir, "rev-list", "--first-parent", "--reverse", oldRev+".."+newRev, "--", shared.PrefixPath(modPrefix, shared.SignersDir))
		if err != nil {
			return VerifiedCommit{}, nil, fmt.Errorf("walking signers history %s..%s: %w", oldRev, newRev, err)
		}

		for _, commitSHA := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if commitSHA == "" {
				continue
			}

			verifiedHandoff, err := verifyActiveCommit(ctx, repoDir, commitSHA, active, modPrefix)
			if err != nil {
				return VerifiedCommit{}, nil, fmt.Errorf("chain-of-trust failed at signers update %s: %w", commitSHA, err)
			}

			updated, err := LoadSignersFromGitTree(ctx, repoDir, commitSHA, modPrefix)
			if err != nil {
				return VerifiedCommit{}, nil, fmt.Errorf("loading updated signers at %s: %w", commitSHA, err)
			}
			if !hasActiveSigner(updated) {
				return VerifiedCommit{}, nil, fmt.Errorf("%w: commit %s leaves no active signers", ErrNoSigners, commitSHA)
			}

			prevByFP := revocationMap(active)
			nextByFP := revocationMap(updated)
			for fp, prevUntil := range prevByFP {
				nextUntil, exists := nextByFP[fp]
				if !exists {
					return VerifiedCommit{}, nil, fmt.Errorf("%w: signer %s removed at %s", ErrInvalidRevocation, fp, commitSHA)
				}
				if !prevUntil.IsZero() && nextUntil.IsZero() {
					return VerifiedCommit{}, nil, fmt.Errorf("%w: revoked signer %s reactivated at %s", ErrInvalidRevocation, fp, commitSHA)
				}
				if !prevUntil.IsZero() && nextUntil.After(prevUntil) {
					firstRevokeTime, revErr := FirstRevokeCommitTime(ctx, repoDir, commitSHA, fp, modPrefix)
					if revErr != nil {
						return VerifiedCommit{}, nil, revErr
					}
					if nextUntil.After(firstRevokeTime) {
						return VerifiedCommit{}, nil, fmt.Errorf("%w: revocation cutoff %s for %s exceeds original revocation commit time %s at %s",
							ErrInvalidRevocation, nextUntil.Format(time.RFC3339), fp, firstRevokeTime.Format(time.RFC3339), commitSHA)
					}
				}
			}

			handoffs = append(handoffs, handoffRecord{
				sha:           commitSHA,
				fingerprint:   verifiedHandoff.Fingerprint,
				committerTime: verifiedHandoff.CommitterTime,
			})
			active = updated
		}
	}

	finalRevoked := revocationMap(active)
	for _, h := range handoffs {
		until, exists := finalRevoked[h.fingerprint]
		if exists && !until.IsZero() && h.committerTime.After(until) {
			return VerifiedCommit{}, nil, fmt.Errorf("%w: signers handoff %s signed by %s at %s exceeds revocation cutoff %s",
				ErrRevokedSigner, h.sha, h.fingerprint, h.committerTime.Format(time.RFC3339), until.Format(time.RFC3339))
		}
	}

	verified, err := verifyActiveCommit(ctx, repoDir, newRev, active, modPrefix)
	if err != nil {
		return VerifiedCommit{}, nil, err
	}

	return verified, active, nil
}

// FirstRevokeCommitTime returns the committer timestamp of the first commit in rev's history that revoked fingerprint. modPrefix is the repo's module-root prefix ("" or "octo"/".octo").
func FirstRevokeCommitTime(ctx context.Context, repoDir string, rev string, fingerprint string, modPrefix string) (time.Time, error) {
	out, err := git.Run(ctx, repoDir, "rev-list", "--first-parent", "--reverse", rev, "--", shared.PrefixPath(modPrefix, shared.SignersDir))
	if err != nil {
		return time.Time{}, fmt.Errorf("walking signers history for %s: %w", fingerprint, err)
	}

	for _, commitSHA := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if commitSHA == "" {
			continue
		}
		signers, err := LoadSignersFromGitTree(ctx, repoDir, commitSHA, modPrefix)
		if err != nil {
			return time.Time{}, err
		}
		for _, s := range signers {
			if s.Fingerprint == fingerprint && s.Revoked() {
				raw, readErr := git.Run(ctx, repoDir, "cat-file", "commit", commitSHA)
				if readErr != nil {
					return time.Time{}, fmt.Errorf("reading revocation commit %s: %w", commitSHA, readErr)
				}
				return parseCommitterTime(raw)
			}
		}
	}

	return time.Time{}, fmt.Errorf("%w: no prior revocation commit found for %s in %s", ErrInvalidRevocation, fingerprint, rev)
}

func hasActiveSigner(signers []Signer) bool {
	for _, s := range signers {
		if !s.Revoked() {
			return true
		}
	}

	return false
}

func revocationMap(signers []Signer) map[string]time.Time {
	out := make(map[string]time.Time, len(signers))
	for _, s := range signers {
		prev, exists := out[s.Fingerprint]
		if !exists {
			out[s.Fingerprint] = s.RevokedAt
			continue
		}
		if s.Revoked() && (prev.IsZero() || s.RevokedAt.Before(prev)) {
			out[s.Fingerprint] = s.RevokedAt
		}
	}

	return out
}
