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
	"time"

	"github.com/google/uuid"
	octogit "github.com/octocompose/octo/git"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/octocompose/octoctl/internal/shared"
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
		// Name the module explicitly: bare "go list -m" lists every module of
		// a go.work workspace, which would concatenate both checkout paths.
		cmd := exec.CommandContext(context.Background(), "go", "list", "-m", "-f", "{{ .Dir }}", "github.com/octocompose/octoctl") //nolint:gosec // locates go.mod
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

// GitIdentity isolates the process git identity for tests: generates an SSH
// key pair and points GIT_CONFIG_GLOBAL at a config carrying user.name,
// user.email, user.signingkey, and gpg.format=ssh, so tests never read the
// machine's real git config. Returns the public key line.
func GitIdentity(t *testing.T) string {
	t.Helper()

	privPath, pubLine := GenSSHKeyPair(t, t.TempDir(), "deploy")
	cfgPath := filepath.Join(t.TempDir(), "gitconfig")
	content := "[user]\n\tname = Deployer\n\temail = deploy@example.com\n\tsigningKey = " + privPath + "\n[gpg]\n\tformat = ssh\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(content), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", cfgPath)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	return pubLine
}

// DeploymentRepo turns the hand-assembled deployment at dir into a signed git
// repository: default .gitignore, git init, the test identity registered as
// maintainer and signer under one UUID, and a verified genesis commit of the
// current tree. It returns the test identity's public key line. Tests that
// mutate a deployment built by hand call this after assembling the directory.
func DeploymentRepo(t *testing.T, dir string) string {
	t.Helper()

	pubLine := GitIdentity(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(shared.DefaultGitignore), 0o600))
	require.NoError(t, octogit.Init(dir))

	keyUUID := uuid.New().String()
	for _, role := range []string{"maintainer", "signer"} {
		keyDir := filepath.Join(dir, shared.SigningDir, role, keyUUID, "1")
		require.NoError(t, os.MkdirAll(keyDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(keyDir, "key.pub"), []byte(pubLine+"\n"), 0o644)) //nolint:gosec // public key, world-readable on purpose
	}

	ctx := context.Background()
	require.NoError(t, octogit.StageAll(ctx, dir))
	_, err := octogit.CommitSigned(ctx, dir, "Initial deployment")
	require.NoError(t, err)
	_, err = octogit.Verify(ctx, octogit.Config{Dir: dir}, "", "HEAD")
	require.NoError(t, err)

	return pubLine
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
// line. The key is registered as both maintainer and signer under signing/.
func SignedChartsRepo(t *testing.T, name string) (string, string, string) {
	t.Helper()

	return signedFixtureRepo(t, name, "signing")
}

// SignedVendorRepo is SignedChartsRepo for vendor fixtures whose CUE module
// root (and signing/) lives under octo/ instead of the git root.
func SignedVendorRepo(t *testing.T, name string) (string, string, string) {
	t.Helper()

	return signedFixtureRepo(t, name, "octo/signing")
}

func signedFixtureRepo(t *testing.T, name string, signingRel string) (string, string, string) {
	t.Helper()

	src := Fixture(t, name)
	repoDir := t.TempDir()
	copyDir(t, src, repoDir)

	privPath, pubLine := GenSSHKeyPair(t, t.TempDir(), "maint")
	keyUUID := uuid.New().String()
	for _, role := range []string{"maintainer", "signer"} {
		keyDir := filepath.Join(repoDir, filepath.FromSlash(signingRel), role, keyUUID, "1")
		require.NoError(t, os.MkdirAll(keyDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(keyDir, "key.pub"), []byte(pubLine+"\n"), 0o644)) //nolint:gosec // public key, world-readable on purpose
		require.NoError(t, os.WriteFile(filepath.Join(keyDir, "comment"), []byte("maint\n"), 0o644))    //nolint:gosec // not a secret
	}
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

// SigningHash computes the signing/ tree hash at rev in repoDir.
func SigningHash(t *testing.T, repoDir string, rev string) string {
	t.Helper()
	cfg := octogit.Config{Dir: repoDir}
	h, err := octogit.LoadPinHash(t.Context(), cfg, rev)
	require.NoError(t, err)
	return string(h)
}

// WriteDualSigningKey writes pubLine under both maintainer and signer with one
// UUID, mirroring the octoctl scaffold, so the key can author genesis store
// edits and history commits. Returns the key UUID.
func WriteDualSigningKey(t *testing.T, repoDir string, pubLine string) string {
	t.Helper()
	keyUUID := uuid.New().String()
	for _, role := range []string{"maintainer", "signer"} {
		keyDir := filepath.Join(repoDir, shared.SigningDir, role, keyUUID, "1")
		require.NoError(t, os.MkdirAll(keyDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(keyDir, "key.pub"), []byte(pubLine+"\n"), 0o644)) //nolint:gosec // public key, world-readable on purpose
	}
	return keyUUID
}

// PubKeyFingerprint returns the SHA256 fingerprint of an SSH public key line.
func PubKeyFingerprint(t *testing.T, pubLine string) string {
	t.Helper()
	pubKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pubLine)) //nolint:dogsled // ssh.ParseAuthorizedKey returns 5 values
	require.NoError(t, err)
	return ssh.FingerprintSHA256(pubKey)
}

// VerifySignedBy verifies that rev in repoDir is signed by the key with the
// given fingerprint. Uses crypto-only verification (no chain walk).
func VerifySignedBy(t *testing.T, repoDir string, rev string, fingerprint string) {
	t.Helper()
	cfg := octogit.Config{Dir: repoDir}
	commit, err := octogit.VerifySignature(t.Context(), cfg, rev)
	require.NoError(t, err)
	require.Equal(t, fingerprint, commit.Fingerprint)
}

// RevokeKey writes an expiry file for a key identified by fingerprint.
func RevokeKey(t *testing.T, repoDir string, fingerprint string, until time.Time, reason string) {
	t.Helper()
	cfg := octogit.Config{Dir: repoDir}
	keys, err := octogit.LoadKeys(t.Context(), cfg, "HEAD")
	require.NoError(t, err)
	matched := 0
	for _, k := range keys {
		if k.Fingerprint == fingerprint {
			err := octogit.RevokeKey(cfg, k.Ref(), until, reason)
			require.NoError(t, err)
			matched++
		}
	}
	require.NotZero(t, matched, "key with fingerprint %s not found", fingerprint)
}
