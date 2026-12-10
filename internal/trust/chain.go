package trust

import (
	"context"
	"fmt"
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
	// Reverse is applied after the full first-parent walk: picking a max-count
	// first would select the newest signers/ commit instead of the earliest anchor.
	signersPath := shared.PrefixPath(modPrefix, shared.SignersDir)
	out, err := git.RevList(ctx, repoDir, git.RevListOptions{From: rev, FirstParent: true, Reverse: true, Path: signersPath})
	if err != nil {
		return VerifiedCommit{}, nil, fmt.Errorf("walking signers history: %w", err)
	}
	shas := splitLines(out)

	first := ""
	if len(shas) > 0 {
		first = shas[0]
	}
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
	signersPath := shared.PrefixPath(modPrefix, shared.SignersDir)

	if oldRev != "" && oldRev != newRev {
		ancestor, err := git.IsAncestor(ctx, repoDir, oldRev, newRev)
		if err != nil {
			return VerifiedCommit{}, nil, fmt.Errorf("checking ancestry %s..%s: %w", oldRev, newRev, err)
		}
		if !ancestor {
			return VerifiedCommit{}, nil, fmt.Errorf("%w: %s is not an ancestor of %s", ErrHistoryRewritten, oldRev, newRev)
		}

		out, err := git.RevList(ctx, repoDir, git.RevListOptions{Range: oldRev + ".." + newRev, FirstParent: true, Reverse: true, Path: signersPath})
		if err != nil {
			return VerifiedCommit{}, nil, fmt.Errorf("walking signers history %s..%s: %w", oldRev, newRev, err)
		}

		for _, commitSHA := range splitLines(out) {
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
	out, err := git.RevList(ctx, repoDir, git.RevListOptions{From: rev, FirstParent: true, Reverse: true, Path: shared.PrefixPath(modPrefix, shared.SignersDir)})
	if err != nil {
		return time.Time{}, fmt.Errorf("walking signers history for %s: %w", fingerprint, err)
	}

	for _, commitSHA := range splitLines(out) {
		signers, err := LoadSignersFromGitTree(ctx, repoDir, commitSHA, modPrefix)
		if err != nil {
			return time.Time{}, err
		}
		for _, s := range signers {
			if s.Fingerprint == fingerprint && s.Revoked() {
				raw, readErr := git.CatFileCommit(ctx, repoDir, commitSHA)
				if readErr != nil {
					return time.Time{}, fmt.Errorf("reading revocation commit %s: %w", commitSHA, readErr)
				}
				return parseCommitterTime(raw)
			}
		}
	}

	return time.Time{}, fmt.Errorf("%w: no prior revocation commit found for %s in %s", ErrInvalidRevocation, fingerprint, rev)
}

// splitLines splits rev-list style output into non-empty trimmed lines.
func splitLines(shas []string) []string {
	var out []string
	for _, sha := range shas {
		if strings.TrimSpace(sha) != "" {
			out = append(out, strings.TrimSpace(sha))
		}
	}
	return out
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
