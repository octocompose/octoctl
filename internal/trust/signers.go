package trust

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	octoforge "github.com/octocompose/octo/forge"
	octogit "github.com/octocompose/octo/git"
	"golang.org/x/crypto/ssh"

	"github.com/octocompose/octoctl/internal/shared"
)

// ListSigners returns the deployment's own signing/ keys at HEAD.
func ListSigners(ctx context.Context, cwd string) (octogit.Keys, error) {
	root, err := shared.DeploymentRepoRoot(cwd)
	if err != nil {
		return nil, err
	}
	return octogit.LoadKeys(ctx, octogit.Config{Dir: root}, "HEAD")
}

// ResolveSource parses a trust add source into SSH public key lines: a path
// to a public key file, a literal key line, or github:<user>.
func ResolveSource(ctx context.Context, cwd string, source string) ([]string, error) {
	trimmed := strings.TrimSpace(source)
	if trimmed == "" {
		return nil, fmt.Errorf("empty key source")
	}

	if user, ok := strings.CutPrefix(trimmed, "github:"); ok {
		api := strings.TrimSpace(os.Getenv("OCTOCOMPOSE_GITHUB_API"))
		token, _ := octoforge.ResolveToken(ctx, "github.com", "github")
		keys, err := octoforge.FetchGitHubSigningKeys(ctx, api, user, token)
		if err != nil {
			return nil, err
		}
		if len(keys) == 0 {
			return nil, fmt.Errorf("github:%s has no SSH signing keys", user)
		}
		lines := make([]string, 0, len(keys))
		for _, k := range keys {
			lines = append(lines, strings.TrimSpace(k.Key))
		}
		return lines, nil
	}

	if strings.Contains(trimmed, " ") {
		return []string{trimmed}, nil
	}

	data, err := os.ReadFile(shared.ResolvePath(cwd, trimmed))
	if err != nil {
		return nil, fmt.Errorf("reading key file %s: %w", trimmed, err)
	}
	return []string{strings.TrimSpace(string(data))}, nil
}

// AddSigners registers public key lines in the deployment's signing/ store
// under role and commits the store edit. The invoking key must be an active
// maintainer: store edits are maintainer-signed by chain rule.
func AddSigners(ctx context.Context, cwd string, pubLines []string, role string) ([]octogit.Key, error) {
	root, err := shared.DeploymentRepoRoot(cwd)
	if err != nil {
		return nil, err
	}
	if role != "maintainer" && role != "signer" {
		return nil, fmt.Errorf("invalid role %q (expected maintainer or signer)", role)
	}
	if err := requireMaintainer(ctx, root); err != nil {
		return nil, err
	}

	cfg := octogit.Config{Dir: root}
	added := make([]octogit.Key, 0, len(pubLines))
	for _, line := range pubLines {
		pubKey, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(line)) //nolint:dogsled // ssh.ParseAuthorizedKey returns 5 values
		if err != nil {
			return nil, fmt.Errorf("invalid SSH public key line %q: %w", line, err)
		}
		pubLine := strings.TrimSpace(line)
		key := octogit.Key{
			Role:    role,
			UUID:    uuid.New().String(),
			Version: 1,
			Pub:     pubLine,
			Comment: strings.TrimSpace(comment),
		}
		if err := octogit.AddKey(cfg, key); err != nil {
			return nil, err
		}
		key.Fingerprint = ssh.FingerprintSHA256(pubKey)
		added = append(added, key)
	}

	_, err = shared.CommitDeployment(ctx, root, fmt.Sprintf("trust: add %d %s key(s)", len(added), role))
	if err != nil {
		return nil, err
	}
	return added, nil
}

// RevokeSigner writes a time-bounded expiry for the key matching target
// (fingerprint or UUID) and commits the store edit.
func RevokeSigner(ctx context.Context, cwd string, target string, until time.Time, reason string) (octogit.Key, error) {
	root, err := shared.DeploymentRepoRoot(cwd)
	if err != nil {
		return octogit.Key{}, err
	}
	if err := requireMaintainer(ctx, root); err != nil {
		return octogit.Key{}, err
	}

	cfg := octogit.Config{Dir: root}
	keys, err := octogit.LoadKeys(ctx, cfg, "HEAD")
	if err != nil {
		return octogit.Key{}, err
	}
	var matched []octogit.Key
	for _, k := range keys {
		if k.Fingerprint == target || k.UUID == target {
			matched = append(matched, k)
		}
	}
	if len(matched) == 0 {
		return octogit.Key{}, fmt.Errorf("%w: no deployment signer matches %q (match by fingerprint or UUID)", shared.ErrNotFound, target)
	}

	for _, k := range matched {
		if err := octogit.RevokeKey(cfg, k.Ref(), until, reason); err != nil {
			return octogit.Key{}, err
		}
	}
	_, err = shared.CommitDeployment(ctx, root, "trust: revoke "+matched[0].Fingerprint)
	if err != nil {
		return octogit.Key{}, err
	}
	return matched[0], nil
}

// requireMaintainer checks the invoking user's signing key is an active
// maintainer in the deployment's store.
func requireMaintainer(ctx context.Context, root string) error {
	fingerprint, err := octogit.SignerFingerprint(root)
	if err != nil {
		return err
	}
	keys, err := octogit.LoadKeys(ctx, octogit.Config{Dir: root}, "HEAD")
	if err != nil {
		return fmt.Errorf("loading deployment signers: %w", err)
	}
	for _, k := range keys {
		if k.Fingerprint == fingerprint && k.Role == "maintainer" && !k.Revoked(time.Now()) {
			return nil
		}
	}
	return fmt.Errorf("signing key %s is not an active deployment maintainer; store edits are maintainer-signed", fingerprint)
}
