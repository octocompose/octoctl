package publish

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/shared"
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
// (expiry file), optionally staging and signing the revocation commit.
func SignersRevoke(ctx context.Context, out io.Writer, opts RevokeOptions) error {
	// opts.RepoRoot may be the git root of a vendor repo; the module root
	// (holding cue.mod/ and signing/) can sit under octo/ or .octo/.
	modRoot := shared.FindChartRepoRoot(opts.RepoRoot)
	if modRoot == "" {
		modRoot = opts.RepoRoot
	}
	gitRoot := modRoot
	top, topErr := octogit.ShowToplevel(modRoot)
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

	cfg := octogit.Config{Dir: gitRoot, Prefix: modPrefix}

	keys, err := octogit.LoadKeys(ctx, cfg, "HEAD")
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return fmt.Errorf("%w in %s", octogit.ErrNoKeys, filepath.Join(modRoot, shared.SigningDir))
	}

	targetFP, targetRef, err := resolveKeyFingerprint(keys, opts.Target)
	if err != nil {
		return err
	}

	var matched []octogit.Key
	activeRemaining := 0
	for _, k := range keys {
		if k.Fingerprint == targetFP {
			matched = append(matched, k)
			continue
		}
		if !k.Revoked(time.Now()) {
			activeRemaining++
		}
	}

	var existingUntil time.Time
	if len(matched) > 0 {
		existingUntil = matched[0].Expiry
	}

	now := time.Now().UTC().Truncate(time.Second)
	until := now
	if opts.UntilRaw != "" {
		parsed, parseErr := time.Parse(time.RFC3339, opts.UntilRaw)
		if parseErr != nil {
			return fmt.Errorf("%w: invalid --until timestamp %q: %w", octogit.ErrInvalidRevocation, opts.UntilRaw, parseErr)
		}
		until = parsed.UTC().Truncate(time.Second)
	}
	if until.After(now) {
		return fmt.Errorf("%w: --until %s is in the future (now is %s)",
			octogit.ErrInvalidRevocation, until.Format(time.RFC3339), now.Format(time.RFC3339))
	}

	if !existingUntil.IsZero() && until.After(existingUntil) {
		firstRevokeTime, revErr := octogit.FirstRevoke(ctx, cfg, "HEAD", targetFP)
		if revErr != nil {
			return revErr
		}
		if until.After(firstRevokeTime) {
			return fmt.Errorf("%w: --until %s exceeds original revocation commit time %s",
				octogit.ErrInvalidRevocation, until.Format(time.RFC3339), firstRevokeTime.Format(time.RFC3339))
		}
	}

	if activeRemaining == 0 {
		return fmt.Errorf("%w: revoking %s would leave no active signers", octogit.ErrNoKeys, targetFP)
	}

	if !opts.NoCommit {
		// The revocation commit writes an expiry under signing/: a store edit,
		// so the chain rule requires a maintainer-role key.
		localFP, keyErr := verifyLocalSigningKeyTrusted(modRoot, "maintainer")
		if keyErr != nil {
			return keyErr
		}
		if localFP == targetFP {
			return fmt.Errorf("%w: cannot revoke your own signing key %s", octogit.ErrRevokedSigner, targetFP)
		}
	}

	_, err = octogit.Verify(ctx, cfg, "", "HEAD")
	if err != nil {
		return fmt.Errorf("preflight trust chain check failed: %w", err)
	}

	// Walk signing/ history to find handoff commits by the target key.
	signingPath := shared.PrefixPath(modPrefix, shared.SigningDir)
	signersOut, err := octogit.RevList(ctx, gitRoot, octogit.RevListOptions{From: "HEAD", FirstParent: true, Path: signingPath})
	if err != nil {
		return fmt.Errorf("walking signing history: %w", err)
	}

	var latestHandoffSHA string
	var latestHandoffTime time.Time
	for _, sha := range signersOut {
		if sha == "" {
			continue
		}
		inspected, inspectErr := octogit.VerifySignature(ctx, cfg, sha)
		if inspectErr != nil {
			return fmt.Errorf("inspecting signing handoff %s: %w", sha, inspectErr)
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
		return fmt.Errorf("%w: --until %s is earlier than signing/ handoff commit %s (%s); minimum safe --until is %s",
			octogit.ErrInvalidRevocation,
			until.Format(time.RFC3339),
			latestHandoffSHA,
			latestHandoffTime.Format(time.RFC3339),
			latestHandoffTime.Format(time.RFC3339),
		)
	}

	allCommitsOut, err := octogit.RevList(ctx, gitRoot, octogit.RevListOptions{From: "HEAD", FirstParent: true})
	if err != nil {
		return fmt.Errorf("listing commits: %w", err)
	}

	validCount := 0
	var invalidatedSHAs []string
	invalidatedReleases := map[string]struct{}{}
	for _, sha := range allCommitsOut {
		if sha == "" {
			continue
		}
		inspected, inspectErr := octogit.VerifySignature(ctx, cfg, sha)
		if inspectErr != nil || inspected.Fingerprint != targetFP {
			continue
		}
		if !inspected.CommitterTime.After(until) {
			validCount++
			continue
		}

		invalidatedSHAs = append(invalidatedSHAs, sha)
		diffOut, diffErr := octogit.DiffTreeRoot(ctx, gitRoot, sha)
		if diffErr != nil {
			return fmt.Errorf("listing files in %s: %w", sha, diffErr)
		}
		for _, p := range diffOut {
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
	for _, k := range matched {
		names = append(names, k.Role+"/"+k.UUID)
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

	if len(invalidatedSHAs) > 0 {
		_, err = fmt.Fprintln(out, "  warning: the repository fails verification until the invalidated commits are re-signed")
		if err != nil {
			return err
		}
	}

	if opts.DryRun {
		return nil
	}

	var stagePaths []string
	for _, k := range matched {
		err = octogit.RevokeKey(cfg, k.Ref(), until, opts.Reason)
		if err != nil {
			return err
		}
		ref := k.Ref()
		stagePaths = append(stagePaths, shared.PrefixPath(modPrefix,
			path.Join(shared.SigningDir, ref.Role, ref.UUID, strconv.Itoa(ref.Version), "expiry")))
	}

	if opts.NoCommit {
		return nil
	}

	msg := fmt.Sprintf("chore(signing): revoke %s until %s", targetRef, until.Format(time.RFC3339))
	head, err := octogit.ResolveRevision(ctx, gitRoot, "HEAD")
	if err != nil {
		return err
	}
	_, err = octogit.CommitPathsSigned(ctx, gitRoot, msg, stagePaths...)
	if err != nil {
		return fmt.Errorf("creating signed revocation commit: %w", err)
	}
	// Invalidated commits fail the chain by design; the warning above says so.
	if len(invalidatedSHAs) == 0 {
		_, err = octogit.Verify(ctx, cfg, "", "HEAD")
		if err != nil {
			resetErr := octogit.ResetKeepWorktree(ctx, gitRoot, head)
			return errors.Join(fmt.Errorf("revocation commit failed verification and was undone, the expiry files are left uncommitted: %w", err), resetErr)
		}
	}

	_, err = fmt.Fprintf(out, "committed %s\n", msg)
	return err
}

func resolveKeyFingerprint(keys []octogit.Key, target string) (string, string, error) {
	if strings.HasPrefix(target, "SHA256:") {
		for _, k := range keys {
			if k.Fingerprint == target {
				return k.Fingerprint, k.Role + "/" + k.UUID, nil
			}
		}
		return "", "", fmt.Errorf("key fingerprint %s not found in signing/", target)
	}

	// Match by role/uuid or role/uuid/version path.
	cleaned := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(target)), "signing/")
	parts := strings.Split(cleaned, "/")
	if len(parts) >= 2 {
		for _, k := range keys {
			if k.Role == parts[0] && k.UUID == parts[1] {
				if len(parts) >= 3 {
					if fmt.Sprintf("v%d", k.Version) == parts[2] || fmt.Sprintf("%d", k.Version) == parts[2] {
						return k.Fingerprint, k.Role + "/" + k.UUID, nil
					}
					continue
				}
				return k.Fingerprint, k.Role + "/" + k.UUID, nil
			}
		}
	}

	return "", "", fmt.Errorf("key %q not found in signing/", target)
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
		_, err := shared.ParseVersion(parts[2] + "/" + parts[3])
		if err != nil {
			return ""
		}
		return strings.Join(parts[:4], "/")
	}
	if len(parts) < 3 || parts[0] != modPrefix {
		return ""
	}
	_, err := shared.ParseVersion(parts[1] + "/" + parts[2])
	if err != nil {
		return ""
	}
	return strings.Join(parts[:3], "/")
}
