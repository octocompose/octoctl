// Package testutil provides shared helpers for octoctl tests: fixture
// resolution, runtime SSH key generation, signed local Git chart repos, and
// engine test harnesses. Test-only: never import from non-test code.
package testutil

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

var (
	rootOnce sync.Once
	rootPath string
)

// RepoRoot is the absolute path of the octoctl module checkout, so nothing
// depends on the test's working directory.
func RepoRoot(t *testing.T) string {
	t.Helper()

	// Not t.Context(): the first caller may be a t.Cleanup, whose one is canceled.
	rootOnce.Do(func() {
		out := &bytes.Buffer{}
		cmd := exec.CommandContext(context.Background(), "go", "list", "-m", "-f", "{{ .Dir }}") //nolint:gosec // locates go.mod
		cmd.Stdout = out
		require.NoError(t, cmd.Run(), "cannot determine the path of the go.mod")

		rootPath = strings.TrimSpace(out.String())
	})

	return rootPath
}

// Fixture returns the absolute path to octoctl/test/fixtures/<name>/<rel...>.
func Fixture(t *testing.T, name string, rel ...string) string {
	t.Helper()

	p := filepath.Join(append([]string{RepoRoot(t), "test", "fixtures", name}, rel...)...)
	_, err := os.Stat(p)
	require.NoError(t, err, "fixture %s not found at %s", name, p)

	return p
}

// GenSSHKeyPair generates an ed25519 SSH key pair in dir and returns the
// private key path and the authorized-keys public key line.
func GenSSHKeyPair(t *testing.T, dir string, name string) (string, string) {
	t.Helper()

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))

	pemBlock, err := ssh.MarshalPrivateKey(priv, "")
	require.NoError(t, err)

	privPath := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(privPath, pem.EncodeToMemory(pemBlock), 0o600))
	require.NoError(t, os.WriteFile(privPath+".pub", []byte(pubLine+"\n"), 0o644)) //nolint:gosec // public key, world-readable on purpose

	return privPath, pubLine
}

// RunGit runs git in dir and returns trimmed stdout, failing the test on error.
func RunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // executes git CLI
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, string(out))

	return strings.TrimSpace(string(out))
}

// SignedChartsRepo copies the test/fixtures/<name> charts monorepo into a
// temp dir, git-inits it with a freshly generated SSH signing key, and makes
// one signed commit. Returns the repo dir, private key path, and public key
// line. Use with WriteSigner-equivalent file writes before the first commit
// if the fixture needs a specific signers/ entry.
func SignedChartsRepo(t *testing.T, name string) (string, string, string) {
	t.Helper()

	return signedFixtureRepo(t, name, "signers")
}

// SignedVendorRepo is SignedChartsRepo for vendor fixtures whose CUE module
// root (and signers/) lives under octo/ instead of the git root.
func SignedVendorRepo(t *testing.T, name string) (string, string, string) {
	t.Helper()

	return signedFixtureRepo(t, name, "octo/signers")
}

func signedFixtureRepo(t *testing.T, name string, signersRel string) (string, string, string) {
	t.Helper()

	src := Fixture(t, name)
	repoDir := t.TempDir()
	copyDir(t, src, repoDir)

	privPath, pubLine := GenSSHKeyPair(t, t.TempDir(), "maint")
	signersDir := filepath.Join(repoDir, filepath.FromSlash(signersRel), "maint")
	require.NoError(t, os.MkdirAll(signersDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(signersDir, "key1.pub"), []byte(pubLine+"\n"), 0o644)) //nolint:gosec // public key, world-readable on purpose
	RunGit(t, repoDir, "init", "-b", "main")
	RunGit(t, repoDir, "config", "user.name", "Maintainer")
	RunGit(t, repoDir, "config", "user.email", "maint@example.com")
	RunGit(t, repoDir, "config", "gpg.format", "ssh")
	RunGit(t, repoDir, "config", "user.signingkey", privPath)
	RunGit(t, repoDir, "add", "-A")
	RunGit(t, repoDir, "commit", "-S", "-m", "chore: bootstrap fixture repo")

	return repoDir, privPath, pubLine
}

// Normalize replaces absolute paths in s with placeholders for snapshot
// portability.
func Normalize(s string, replacements map[string]string) string {
	for abs, placeholder := range replacements {
		s = strings.ReplaceAll(s, abs, placeholder)
	}

	return s
}

func copyDir(t *testing.T, src string, dst string) {
	t.Helper()

	err := filepath.WalkDir(src, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		data, err := os.ReadFile(p) //nolint:gosec // fixture copy from trusted test tree
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600) //nolint:gosec // fixture copy from trusted test tree
	})
	require.NoError(t, err)
}
