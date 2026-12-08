package trust

import (
	"context"
	"fmt"
	"strings"
)

// VerifyRepoAt verifies rev and every signers/ handoff commit leading to it against the
// repo's root signers/, anchoring the chain at the first commit that introduced signers/
// (self-anchored, TOFU-style). Returns the verified commit and active signers at rev.
func VerifyRepoAt(ctx context.Context, repoDir string, rev string) (VerifiedCommit, []Signer, error) {
	// Do not pass --max-count=1 with --reverse: git applies --max-count before reversing,
	// which would pick the newest signers/ commit instead of the earliest anchor.
	out, err := runGit(ctx, repoDir, "rev-list", "--reverse", "--topo-order", rev, "--", "signers")
	if err != nil {
		return VerifiedCommit{}, nil, fmt.Errorf("walking signers history: %w", err)
	}

	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if first == "" {
		return VerifiedCommit{}, nil, ErrNoSigners
	}

	anchor, err := LoadSignersFromGitTree(ctx, repoDir, first)
	if err != nil {
		return VerifiedCommit{}, nil, err
	}
	if len(anchor) == 0 {
		return VerifiedCommit{}, nil, fmt.Errorf("%w: commit %s emptied signers/", ErrNoSigners, first)
	}

	verified, err := VerifyCommit(ctx, repoDir, first, anchor)
	if err != nil {
		return VerifiedCommit{}, nil, fmt.Errorf("chain-of-trust anchor %s: %w", first, err)
	}
	if first == rev {
		return verified, anchor, nil
	}

	return VerifyChain(ctx, repoDir, first, rev, anchor)
}

// VerifyChain walks oldRev..newRev verifying every signers/ handoff commit and final newRev.
func VerifyChain(ctx context.Context, repoDir string, oldRev string, newRev string, trusted []Signer) (VerifiedCommit, []Signer, error) {
	if len(trusted) == 0 {
		return VerifiedCommit{}, nil, ErrNoSigners
	}

	active := trusted

	if oldRev != "" && oldRev != newRev {
		out, err := runGit(ctx, repoDir, "rev-list", "--reverse", "--topo-order", oldRev+".."+newRev, "--", "signers")
		if err != nil {
			return VerifiedCommit{}, nil, fmt.Errorf("walking signers history %s..%s: %w", oldRev, newRev, err)
		}

		for _, commitSHA := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if commitSHA == "" {
				continue
			}

			_, err = VerifyCommit(ctx, repoDir, commitSHA, active)
			if err != nil {
				return VerifiedCommit{}, nil, fmt.Errorf("chain-of-trust failed at signers update %s: %w", commitSHA, err)
			}

			updated, err := LoadSignersFromGitTree(ctx, repoDir, commitSHA)
			if err != nil {
				return VerifiedCommit{}, nil, fmt.Errorf("loading updated signers at %s: %w", commitSHA, err)
			}
			if len(updated) == 0 {
				return VerifiedCommit{}, nil, fmt.Errorf("%w: commit %s emptied signers/", ErrNoSigners, commitSHA)
			}

			active = updated
		}
	}

	verified, err := VerifyCommit(ctx, repoDir, newRev, active)
	if err != nil {
		return VerifiedCommit{}, nil, err
	}

	return verified, active, nil
}
