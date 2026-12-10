package publish

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/trust"
)

// RevokeOptions carries what the chart signers revoke command reads.
type RevokeOptions struct {
	RepoRoot string
	Target   string
	UntilRaw string
	Reason   string
	DryRun   bool
	NoCommit bool
}

// SignersRevoke revokes an SSH signer key with a time-bounded cutoff
// (.pub.revoked), optionally staging and signing the revocation commit.
func SignersRevoke(ctx context.Context, out io.Writer, opts RevokeOptions) error {
	// opts.RepoRoot may be the git root of a vendor repo; the module root
	// (holding cue.mod/ and signers/) can sit under octo/ or .octo/.
	modRoot := git.FindChartRepoRoot(opts.RepoRoot)
	if modRoot == "" {
		modRoot = opts.RepoRoot
	}
	gitRoot := modRoot
	top, topErr := git.ShowToplevel(ctx, modRoot)
	if topErr == nil {
		gitRoot = top
	}
	modPrefix := ""
	rel, relErr := filepath.Rel(gitRoot, modRoot)
	if relErr == nil {
		modPrefix = filepath.ToSlash(rel)
		if modPrefix == "." {
			modPrefix = ""
		}
	}
	signersGitPath := git.PrefixPath(modPrefix, shared.SignersDir)

	signersDir := filepath.Join(modRoot, shared.SignersDir)
	signers, err := trust.LoadSigners(signersDir)
	if err != nil {
		return err
	}
	if len(signers) == 0 {
		return fmt.Errorf("%w in %s", trust.ErrNoSigners, signersDir)
	}

	targetFP, err := resolveSignerFingerprint(signers, opts.Target)
	if err != nil {
		return err
	}

	var matched []trust.Signer
	activeRemaining := 0
	for _, s := range signers {
		if s.Fingerprint == targetFP {
			matched = append(matched, s)
			continue
		}
		if !s.Revoked() {
			activeRemaining++
		}
	}
	existingUntil := matched[0].RevokedAt

	now := time.Now().UTC().Truncate(time.Second)
	until := now
	if opts.UntilRaw != "" {
		parsed, parseErr := time.Parse(time.RFC3339, opts.UntilRaw)
		if parseErr != nil {
			return fmt.Errorf("%w: invalid --until timestamp %q: %w", trust.ErrInvalidRevocation, opts.UntilRaw, parseErr)
		}
		until = parsed.UTC().Truncate(time.Second)
	}
	if until.After(now) {
		return fmt.Errorf("%w: --until %s is in the future (now is %s)",
			trust.ErrInvalidRevocation, until.Format(time.RFC3339), now.Format(time.RFC3339))
	}

	if !existingUntil.IsZero() && until.After(existingUntil) {
		firstRevokeTime, revErr := trust.FirstRevokeCommitTime(ctx, gitRoot, "HEAD", targetFP, modPrefix)
		if revErr != nil {
			return revErr
		}
		if until.After(firstRevokeTime) {
			return fmt.Errorf("%w: --until %s exceeds original revocation commit time %s",
				trust.ErrInvalidRevocation, until.Format(time.RFC3339), firstRevokeTime.Format(time.RFC3339))
		}
	}

	if activeRemaining == 0 {
		return fmt.Errorf("%w: revoking %s would leave no active signers", trust.ErrNoSigners, targetFP)
	}

	if !opts.NoCommit {
		localFP, keyErr := verifyLocalSigningKeyTrusted(ctx, modRoot)
		if keyErr != nil {
			return keyErr
		}
		if localFP == targetFP {
			return fmt.Errorf("%w: cannot revoke your own signing key %s", trust.ErrRevokedSigner, targetFP)
		}
	}

	_, _, err = trust.VerifyRepoAt(ctx, gitRoot, "HEAD", modPrefix)
	if err != nil {
		return fmt.Errorf("preflight trust chain check failed: %w", err)
	}

	signersOut, err := git.Run(ctx, gitRoot, "rev-list", "--first-parent", "HEAD", "--", signersGitPath)
	if err != nil {
		return fmt.Errorf("walking signers history: %w", err)
	}

	var latestHandoffSHA string
	var latestHandoffTime time.Time
	for _, sha := range strings.Split(strings.TrimSpace(string(signersOut)), "\n") {
		if sha == "" {
			continue
		}
		inspected, inspectErr := trust.InspectCommitSignature(ctx, gitRoot, sha)
		if inspectErr != nil {
			return fmt.Errorf("inspecting signers handoff %s: %w", sha, inspectErr)
		}
		if inspected.Fingerprint != targetFP {
			continue
		}
		if latestHandoffSHA == "" || inspected.CommitterTime.After(latestHandoffTime) {
			latestHandoffSHA = sha
			latestHandoffTime = inspected.CommitterTime
		}
	}
	if latestHandoffSHA != "" && until.Before(latestHandoffTime) {
		return fmt.Errorf("%w: --until %s is earlier than signers/ handoff commit %s (%s); minimum safe --until is %s",
			trust.ErrInvalidRevocation,
			until.Format(time.RFC3339),
			latestHandoffSHA,
			latestHandoffTime.Format(time.RFC3339),
			latestHandoffTime.Format(time.RFC3339),
		)
	}

	allCommitsOut, err := git.Run(ctx, gitRoot, "rev-list", "--first-parent", "HEAD")
	if err != nil {
		return fmt.Errorf("listing commits: %w", err)
	}

	validCount := 0
	var invalidatedSHAs []string
	invalidatedReleases := map[string]struct{}{}
	for _, sha := range strings.Split(strings.TrimSpace(string(allCommitsOut)), "\n") {
		if sha == "" {
			continue
		}
		inspected, inspectErr := trust.InspectCommitSignature(ctx, gitRoot, sha)
		if inspectErr != nil || inspected.Fingerprint != targetFP {
			continue
		}
		if !inspected.CommitterTime.After(until) {
			validCount++
			continue
		}

		invalidatedSHAs = append(invalidatedSHAs, sha)
		diffOut, diffErr := git.Run(ctx, gitRoot, "diff-tree", "--no-commit-id", "--name-only", "-r", "--root", sha)
		if diffErr != nil {
			return fmt.Errorf("listing files in %s: %w", sha, diffErr)
		}
		for _, p := range strings.Split(strings.TrimSpace(string(diffOut)), "\n") {
			rel := extractReleaseDir(p, modPrefix)
			if rel != "" {
				invalidatedReleases[rel] = struct{}{}
			}
		}
	}

	releaseList := make([]string, 0, len(invalidatedReleases))
	for rel := range invalidatedReleases {
		releaseList = append(releaseList, rel)
	}
	slices.Sort(releaseList)

	names := make([]string, 0, len(matched))
	for _, s := range matched {
		names = append(names, s.Name)
	}
	_, err = fmt.Fprintf(out, "Revoking %s (%s) until %s\n", strings.Join(names, ", "), targetFP, until.Format(time.RFC3339))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "  historical commits valid (<= until): %d\n", validCount)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "  commits invalidated (> until): %d\n", len(invalidatedSHAs))
	if err != nil {
		return err
	}
	for _, sha := range invalidatedSHAs {
		_, err = fmt.Fprintf(out, "    commit %s\n", sha)
		if err != nil {
			return err
		}
	}
	for _, rel := range releaseList {
		_, err = fmt.Fprintf(out, "    release %s\n", rel)
		if err != nil {
			return err
		}
	}

	if opts.DryRun {
		return nil
	}

	stagePaths := make([]string, 0, len(matched))
	for _, s := range matched {
		err = trust.WriteRevocation(signersDir, s.Name, until, opts.Reason)
		if err != nil {
			return err
		}
		stagePaths = append(stagePaths, git.PrefixPath(modPrefix, "signers/"+s.Name+".revoked"))
	}

	if opts.NoCommit {
		return nil
	}

	addArgs := append([]string{"add", "--"}, stagePaths...)
	_, err = git.Run(ctx, gitRoot, addArgs...)
	if err != nil {
		return fmt.Errorf("staging revocation files: %w", err)
	}

	msg := fmt.Sprintf("chore(signers): revoke %s until %s", matched[0].Name, until.Format(time.RFC3339))
	_, err = git.Run(ctx, gitRoot, "commit", "-S", "-m", msg)
	if err != nil {
		return fmt.Errorf("creating signed revocation commit: %w", err)
	}

	_, err = fmt.Fprintf(out, "committed %s\n", msg)
	return err
}

func resolveSignerFingerprint(signers []trust.Signer, target string) (string, error) {
	if strings.HasPrefix(target, "SHA256:") {
		for _, s := range signers {
			if s.Fingerprint == target {
				return s.Fingerprint, nil
			}
		}
		return "", fmt.Errorf("signer fingerprint %s not found in signers/", target)
	}

	withPub := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(target)), "signers/")
	if !strings.HasSuffix(withPub, ".pub") {
		withPub += ".pub"
	}

	for _, s := range signers {
		if s.Name == withPub {
			return s.Fingerprint, nil
		}
	}

	return "", fmt.Errorf("signer %q not found in signers/", target)
}

// extractReleaseDir returns the <...>/vX/rN release dir containing path, or "".
// modPrefix is the repo's module-root prefix: "" for monorepos (apps/...),
// "octo"/".octo" for vendor repos (octo/vX/rN/...).
func extractReleaseDir(path string, modPrefix string) string {
	parts := strings.Split(filepath.ToSlash(path), "/")
	if modPrefix == "" {
		if len(parts) < 4 || parts[0] != shared.AppsDir {
			return ""
		}
		_, err := git.ParseVersion(parts[2] + "/" + parts[3])
		if err != nil {
			return ""
		}
		return strings.Join(parts[:4], "/")
	}
	if len(parts) < 3 || parts[0] != modPrefix {
		return ""
	}
	_, err := git.ParseVersion(parts[1] + "/" + parts[2])
	if err != nil {
		return ""
	}
	return strings.Join(parts[:3], "/")
}
