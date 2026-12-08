package trust_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/octocompose/octoctl/internal/trust"
)

type testSSHKey struct {
	privPath string
	pubLine  string
	signer   trust.Signer
}

func generateSSHKey(t *testing.T, dir string, name string) testSSHKey {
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
	require.NoError(t, os.WriteFile(privPath+".pub", []byte(pubLine+"\n"), 0o644))

	s, err := trust.ParseSigner(name+".pub", []byte(pubLine))
	require.NoError(t, err)

	return testSSHKey{
		privPath: privPath,
		pubLine:  pubLine,
		signer:   s,
	}
}

func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v failed: %s", args, string(out))
	return strings.TrimSpace(string(out))
}

func commitSigned(t *testing.T, repoDir string, key testSSHKey, msg string) string {
	t.Helper()
	gitCmd(t, repoDir, "add", "-A")
	gitCmd(t, repoDir,
		"-c", "gpg.format=ssh",
		"-c", "user.signingkey="+key.privPath,
		"-c", "commit.gpgsign=true",
		"commit", "-S", "-m", msg,
	)
	return gitCmd(t, repoDir, "rev-parse", "HEAD")
}

func TestVerifyCommitAndChainOfTrust(t *testing.T) {
	keysDir := t.TempDir()
	keyA := generateSSHKey(t, keysDir, "alice")
	keyB := generateSSHKey(t, keysDir, "bob")
	keyEvil := generateSSHKey(t, keysDir, "evil")

	repoDir := t.TempDir()
	gitCmd(t, repoDir, "init", "-b", "main")
	gitCmd(t, repoDir, "config", "user.name", "Maintainer")
	gitCmd(t, repoDir, "config", "user.email", "maint@example.com")

	// Commit 1: initial signers/ with alice, signed by alice.
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "alice/yubikey.pub", keyA.pubLine))
	rev1 := commitSigned(t, repoDir, keyA, "initial signers")

	// InspectCommitSignature returns fingerprint without a trust store.
	inspected, err := trust.InspectCommitSignature(context.Background(), repoDir, rev1)
	require.NoError(t, err)
	require.Equal(t, keyA.signer.Fingerprint, inspected.Fingerprint)

	// LoadSignersFromGitTree reads alice's key from Git tree directly.
	initialTrusted, err := trust.LoadSignersFromGitTree(context.Background(), repoDir, rev1)
	require.NoError(t, err)
	require.Len(t, initialTrusted, 1)

	// VerifyCommit succeeds with alice trusted, fails with only bob trusted or empty trust store.
	verified, err := trust.VerifyCommit(context.Background(), repoDir, rev1, initialTrusted)
	require.NoError(t, err)
	require.Equal(t, "alice/yubikey.pub", verified.SignerName)

	_, err = trust.VerifyCommit(context.Background(), repoDir, rev1, []trust.Signer{keyB.signer})
	require.ErrorIs(t, err, trust.ErrUntrustedSigner)

	_, err = trust.VerifyCommit(context.Background(), repoDir, rev1, nil)
	require.ErrorIs(t, err, trust.ErrNoSigners)

	// Commit 2: alice rotates signers/ (adds bob, revokes alice), signed by alice.
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "bob/key1.pub", keyB.pubLine))
	require.NoError(t, trust.RemoveSigner(filepath.Join(repoDir, "signers"), "alice"))
	rev2 := commitSigned(t, repoDir, keyA, "rotate signer alice -> bob")

	// Commit 3: bob publishes chart update, signed by bob.
	appFile := filepath.Join(repoDir, "apps", "penpot", "v2.19.5", "r1", "chart.cue")
	require.NoError(t, os.MkdirAll(filepath.Dir(appFile), 0o750))
	require.NoError(t, os.WriteFile(appFile, []byte("package penpot\n"), 0o600))
	rev3 := commitSigned(t, repoDir, keyB, "publish penpot v2.19.5/r1")

	// VerifyChain from rev1..rev3 follows the alice -> bob handoff and returns bob's updated signer set.
	chainVerified, updated, err := trust.VerifyChain(context.Background(), repoDir, rev1, rev3, initialTrusted)
	require.NoError(t, err)
	require.Equal(t, "bob/key1.pub", chainVerified.SignerName)
	require.Equal(t, keyB.signer.Fingerprint, chainVerified.Fingerprint)
	require.Len(t, updated, 1)
	require.Equal(t, keyB.signer.Fingerprint, updated[0].Fingerprint)
	require.NotEqual(t, rev2, rev3)

	// Direct VerifyCommit on rev3 with old alice-only set fails (alice was revoked!).
	_, err = trust.VerifyCommit(context.Background(), repoDir, rev3, initialTrusted)
	require.ErrorIs(t, err, trust.ErrUntrustedSigner)

	// VerifyRepoAt handles both the single-commit anchor and the self-anchored alice -> bob handoff.
	anchorVerified, anchorSigners, err := trust.VerifyRepoAt(context.Background(), repoDir, rev1)
	require.NoError(t, err)
	require.Equal(t, "alice/yubikey.pub", anchorVerified.SignerName)
	require.Len(t, anchorSigners, 1)

	repoVerified, repoSigners, err := trust.VerifyRepoAt(context.Background(), repoDir, rev3)
	require.NoError(t, err)
	require.Equal(t, "bob/key1.pub", repoVerified.SignerName)
	require.Equal(t, keyB.signer.Fingerprint, repoVerified.Fingerprint)
	require.Len(t, repoSigners, 1)
	require.Equal(t, keyB.signer.Fingerprint, repoSigners[0].Fingerprint)

	// Commit 4: untrusted attacker modifies signers/ to add evil key -> both VerifyChain and VerifyRepoAt MUST reject!
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "evil/key.pub", keyEvil.pubLine))
	revEvil := commitSigned(t, repoDir, keyEvil, "hijack signers")
	_, _, err = trust.VerifyChain(context.Background(), repoDir, rev1, revEvil, initialTrusted)
	require.ErrorIs(t, err, trust.ErrUntrustedSigner)
	_, _, err = trust.VerifyRepoAt(context.Background(), repoDir, revEvil)
	require.ErrorIs(t, err, trust.ErrUntrustedSigner)

	// Unsigned commit fails with ErrUnsignedCommit.
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("unsigned\n"), 0o600))
	gitCmd(t, repoDir, "add", "README.md")
	gitCmd(t, repoDir, "-c", "commit.gpgsign=false", "commit", "-m", "unsigned")
	revUnsigned := gitCmd(t, repoDir, "rev-parse", "HEAD")

	_, err = trust.VerifyCommit(context.Background(), repoDir, revUnsigned, updated)
	require.ErrorIs(t, err, trust.ErrUnsignedCommit)
}

func TestSignersStoreCRUD(t *testing.T) {
	keysDir := t.TempDir()
	keyA := generateSSHKey(t, keysDir, "alice")

	dir := trust.SignersDir(t.TempDir(), "github.com/octocompose/charts")
	empty, err := trust.LoadSigners(dir)
	require.NoError(t, err)
	require.Empty(t, empty)

	require.NoError(t, trust.WriteSigner(dir, "alice/key1", keyA.pubLine))
	loaded, err := trust.LoadSigners(dir)
	require.NoError(t, err)
	require.Len(t, loaded, 1)
	require.Equal(t, "alice/key1.pub", loaded[0].Name)
	require.Equal(t, keyA.signer.Fingerprint, loaded[0].Fingerprint)

	// Reject path traversal and invalid keys.
	require.Error(t, trust.WriteSigner(dir, "../escape.pub", keyA.pubLine))
	require.Error(t, trust.WriteSigner(dir, "bad.pub", "not-an-ssh-key"))

	require.NoError(t, trust.RemoveSigner(dir, "alice/key1"))
	loaded, err = trust.LoadSigners(dir)
	require.NoError(t, err)
	require.Empty(t, loaded)
}

func TestGitHubFetchers(t *testing.T) {
	keysDir := t.TempDir()
	keyA := generateSSHKey(t, keysDir, "alice")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/alice/ssh_signing_keys":
			_ = json.NewEncoder(w).Encode([]trust.GitHubKey{
				{ID: 42, Title: "YubiKey", Key: keyA.pubLine},
			})
		case "/repos/octocompose/charts/collaborators":
			if r.Header.Get("Authorization") != "Bearer secret-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"login": "bob"},
				{"login": "alice"},
			})
		case "/repos/octocompose/charts/pulls/42":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 42,
				"title":  "feat(apps): add myapp v1.0.0/r1",
				"state":  "open",
				"draft":  false,
				"merged": false,
				"base":   map[string]string{"ref": "main"},
				"head":   map[string]string{"sha": "deadbeef1234"},
				"user": map[string]any{
					"login": "contrib",
					"id":    99,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	keys, err := trust.FetchGitHubSigningKeys(context.Background(), srv.URL, "alice", "")
	require.NoError(t, err)
	require.Len(t, keys, 1)
	require.Equal(t, int64(42), keys[0].ID)

	users, err := trust.FetchGitHubPushCollaborators(context.Background(), srv.URL, "octocompose/charts", "secret-tok")
	require.NoError(t, err)
	require.Equal(t, []string{"alice", "bob"}, users)

	pr, err := trust.FetchGitHubPullRequest(context.Background(), srv.URL, "octocompose/charts", 42, "")
	require.NoError(t, err)
	require.Equal(t, "feat(apps): add myapp v1.0.0/r1", pr.Title)
	require.Equal(t, "open", pr.State)
	require.Equal(t, "main", pr.BaseRef)
	require.Equal(t, "deadbeef1234", pr.HeadSHA)
	require.Equal(t, "contrib", pr.AuthorLogin)
	require.Equal(t, int64(99), pr.AuthorID)

	// Invalid PR ID and Unauthorized return errors.
	_, err = trust.FetchGitHubPullRequest(context.Background(), srv.URL, "octocompose/charts", 0, "")
	require.Error(t, err)
	_, err = trust.FetchGitHubPushCollaborators(context.Background(), srv.URL, "octocompose/charts", "")
	require.Error(t, err)
}
