package trust

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/octocompose/octoctl/internal/git"
)

// ResolveSigningPublicKey returns the SSH public key line for a git
// user.signingkey value: a key:: literal or a path to the public key file.
func ResolveSigningPublicKey(signingKey string) (string, error) {
	trimmed := strings.TrimSpace(signingKey)
	if trimmed == "" {
		return "", fmt.Errorf("git user.signingkey is not configured")
	}
	literal, ok := strings.CutPrefix(trimmed, "key::")
	if ok {
		return strings.TrimSpace(literal), nil
	}

	expanded := trimmed
	if strings.HasPrefix(expanded, "~/") {
		home, err := os.UserHomeDir()
		if err == nil {
			expanded = filepath.Join(home, expanded[2:])
		}
	}

	for _, candidate := range []string{expanded, expanded + ".pub"} {
		data, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		_, parseErr := ParseSigner("key.pub", data)
		if parseErr == nil {
			return strings.TrimSpace(string(data)), nil
		}
	}

	return "", fmt.Errorf("cannot read SSH public key from user.signingkey %q", signingKey)
}

// SyncSignersOnHashChange copies the signers tree at rev into signersDir when
// its tree hash changed, reporting whether a sync happened.
func SyncSignersOnHashChange(ctx context.Context, repoDir string, rev string, signersDir string, oldHash string, modPrefix string) (string, bool, error) {
	newHash, err := git.TreeHash(ctx, repoDir, rev, git.PrefixPath(modPrefix, "signers"))
	if err != nil {
		return "", false, err
	}
	if newHash == oldHash {
		return newHash, false, nil
	}

	treeSigners, err := LoadSignersFromGitTree(ctx, repoDir, rev, modPrefix)
	if err != nil {
		return "", false, err
	}
	err = ReplaceSigners(signersDir, treeSigners)
	if err != nil {
		return "", false, err
	}

	return newHash, true, nil
}

// PromptFunc asks the user a question and returns the trimmed answer; the
// engine's PromptLine satisfies it.
type PromptFunc = func(label string, defaultVal string, options ...string) (string, error)

// AddSigner pins a signer key from source (a .pub file path or a key string)
// into signersDir, deriving its relative name when name is empty.
func AddSigner(signersDir string, source string, name string) (Signer, error) {
	var rawKey []byte
	var err error
	_, statErr := os.Stat(source)
	if statErr == nil {
		rawKey, err = os.ReadFile(source)
		if err != nil {
			return Signer{}, fmt.Errorf("reading key file %s: %w", source, err)
		}
		if name == "" {
			name = filepath.Base(source)
		}
	} else {
		rawKey = []byte(source)
		if name == "" {
			name = "key.pub"
		}
	}

	signer, err := ParseSigner(name, rawKey)
	if err != nil {
		return Signer{}, err
	}
	err = WriteSigner(signersDir, name, signer.Raw)
	if err != nil {
		return Signer{}, err
	}

	return signer, nil
}

// AddGitHub fetches username's SSH signing keys from GitHub, lists them on out,
// confirms with prompt (skipped when assumeYes), and pins them under signersDir.
func AddGitHub(ctx context.Context, out io.Writer, prompt PromptFunc, repo string, username string, signersDir string, assumeYes bool) error {
	apiBase, _ := os.LookupEnv("OCTOCOMPOSE_GITHUB_API")
	token, _ := os.LookupEnv("GITHUB_TOKEN")

	keys, err := FetchGitHubSigningKeys(ctx, apiBase, username, token)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return fmt.Errorf("github:%s has no SSH signing keys", username)
	}

	parsed := make([]Signer, 0, len(keys))
	for _, k := range keys {
		rel := fmt.Sprintf("%s/key-%d.pub", username, k.ID)
		s, parseErr := ParseSigner(rel, []byte(k.Key))
		if parseErr != nil {
			return parseErr
		}
		parsed = append(parsed, s)
		_, err = fmt.Fprintf(out, "  %s  %s (%s)\n", s.Name, s.Fingerprint, k.Title)
		if err != nil {
			return err
		}
	}

	if !assumeYes {
		ans, err := prompt(fmt.Sprintf("Trust %d key(s) from github:%s for %s? (y/N)", len(parsed), username, repo), "N")
		if err != nil {
			return err
		}
		if !strings.EqualFold(ans, "y") && !strings.EqualFold(ans, "yes") {
			return fmt.Errorf("aborted by user")
		}
	}

	for _, s := range parsed {
		err = WriteSigner(signersDir, s.Name, s.Raw)
		if err != nil {
			return err
		}
	}

	_, err = fmt.Fprintf(out, "pinned %d key(s) for %s under %s\n", len(parsed), repo, signersDir)
	return err
}

// FormatSignerStatus renders a signer's revocation state for listing.
func FormatSignerStatus(s Signer) string {
	if s.Revoked() {
		return "revoked until " + s.RevokedAt.UTC().Format(time.RFC3339)
	}

	return "active"
}
