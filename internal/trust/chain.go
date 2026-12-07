package trust

import (
	"context"
	"fmt"
	"strings"
)

// VerifyRepoAt verifies rev and every signers/ handoff commit leading to it against the
// repo's root signers/, anchoring the chain at the first commit that introduced signers/
// (self-anchored, TOFU-style). Returns the verified commit.
func VerifyRepoAt(ctx context.Context, repoDir string, rev string, trusted []Signer) (VerifiedCommit, error) {
	if len(trusted) == 0 {
		return VerifiedCommit{}, ErrNoSigners
	}

	out, err := runGit(ctx, repoDir, "rev-list", "--reverse", "--max-count=1", rev, "--", "signers")
	if err != nil {
		return VerifiedCommit{}, fmt.Errorf("walking signers history: %w", err)
	}

	active := trusted
	first := strings.TrimSpace(string(out))
	if first != "" && first != rev {
		anchor, err := LoadSignersFromGitTree(ctx, repoDir, first)
		if err != nil {
			return VerifiedCommit{}, err
		}
		if len(anchor) == 0 {
			return VerifiedCommit{}, fmt.Errorf("%w: commit %s emptied signers/", ErrNoSigners, first)
		}

		_, err = VerifyCommit(ctx, repoDir, first, anchor)
		if err != nil {
			return VerifiedCommit{}, fmt.Errorf("chain-of-trust anchor %s: %w", first, err)
		}

		active = anchor
	}

	_, err = VerifyChain(ctx, repoDir, first, rev, active)
	if err != nil {
		return VerifiedCommit{}, err
	}

	return VerifyCommit(ctx, repoDir, rev, active)
}

// VerifyChain walks oldRev..newRev verifying every signers/ handoff commit and final newRev.
func VerifyChain(ctx context.Context, repoDir string, oldRev string, newRev string, trusted []Signer) ([]Signer, error) {
	if len(trusted) == 0 {
		return nil, ErrNoSigners
	}

	active := trusted

	if oldRev != "" && oldRev != newRev {
		out, err := runGit(ctx, repoDir, "rev-list", "--reverse", "--topo-order", oldRev+".."+newRev, "--", "signers")
		if err != nil {
			return nil, fmt.Errorf("walking signers history %s..%s: %w", oldRev, newRev, err)
		}

		for _, commitSHA := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if commitSHA == "" {
				continue
			}

			_, err = VerifyCommit(ctx, repoDir, commitSHA, active)
			if err != nil {
				return nil, fmt.Errorf("chain-of-trust failed at signers update %s: %w", commitSHA, err)
			}

			updated, err := LoadSignersFromGitTree(ctx, repoDir, commitSHA)
			if err != nil {
				return nil, fmt.Errorf("loading updated signers at %s: %w", commitSHA, err)
			}
			if len(updated) == 0 {
				return nil, fmt.Errorf("%w: commit %s emptied signers/", ErrNoSigners, commitSHA)
			}

			active = updated
		}
	}

	_, err := VerifyCommit(ctx, repoDir, newRev, active)
	if err != nil {
		return nil, err
	}

	return active, nil
}
