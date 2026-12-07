package trust

import (
	"context"
	"fmt"
	"strings"
)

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
