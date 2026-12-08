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
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/octocompose/octoctl/internal/testutil"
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

func gitCmdEnv(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v failed: %s", args, string(out))
	return strings.TrimSpace(string(out))
}

func commitSignedAt(t *testing.T, repoDir string, key testSSHKey, at time.Time, msg string) string {
	t.Helper()
	ts := at.UTC().Format(time.RFC3339)
	env := []string{
		"GIT_AUTHOR_DATE=" + ts,
		"GIT_COMMITTER_DATE=" + ts,
	}
	gitCmdEnv(t, repoDir, env, "add", "-A")
	gitCmdEnv(t, repoDir, env,
		"-c", "gpg.format=ssh",
		"-c", "user.signingkey="+key.privPath,
		"-c", "commit.gpgsign=true",
		"commit", "-S", "-m", msg,
	)
	return gitCmd(t, repoDir, "rev-parse", "HEAD")
}

func initTestRepo(t *testing.T) string {
	t.Helper()
	repoDir := t.TempDir()
	gitCmd(t, repoDir, "init", "-b", "main")
	gitCmd(t, repoDir, "config", "user.name", "Maintainer")
	gitCmd(t, repoDir, "config", "user.email", "maint@example.com")
	return repoDir
}

func TestVerifyCommitAndChainOfTrust(t *testing.T) {
	keysDir := t.TempDir()
	keyA := generateSSHKey(t, keysDir, "alice")
	keyB := generateSSHKey(t, keysDir, "bob")
	keyEvil := generateSSHKey(t, keysDir, "evil")

	repoDir := initTestRepo(t)
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	// Commit 1: initial signers/ with alice, signed by alice.
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "alice/yubikey.pub", keyA.pubLine))
	rev1 := commitSignedAt(t, repoDir, keyA, t0, "initial signers")

	// InspectCommitSignature returns fingerprint and committer time without a trust store.
	inspected, err := trust.InspectCommitSignature(context.Background(), repoDir, rev1)
	require.NoError(t, err)
	require.Equal(t, keyA.signer.Fingerprint, inspected.Fingerprint)
	require.Equal(t, t0, inspected.CommitterTime)

	// LoadSignersFromGitTree reads alice's key from Git tree directly.
	initialTrusted, err := trust.LoadSignersFromGitTree(context.Background(), repoDir, rev1, "")
	require.NoError(t, err)
	require.Len(t, initialTrusted, 1)

	// VerifyCommit succeeds with alice trusted, fails with only bob trusted or empty trust store.
	verified, err := trust.VerifyCommit(context.Background(), repoDir, rev1, initialTrusted, "")
	require.NoError(t, err)
	require.Equal(t, "alice/yubikey.pub", verified.SignerName)
	require.Equal(t, t0, verified.CommitterTime)

	_, err = trust.VerifyCommit(context.Background(), repoDir, rev1, []trust.Signer{keyB.signer}, "")
	require.ErrorIs(t, err, trust.ErrUntrustedSigner)

	_, err = trust.VerifyCommit(context.Background(), repoDir, rev1, nil, "")
	require.ErrorIs(t, err, trust.ErrNoSigners)

	// Commit 2: alice adds bob (keeping alice's .pub file).
	t1 := t0.Add(time.Hour)
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "bob/key1.pub", keyB.pubLine))
	rev2 := commitSignedAt(t, repoDir, keyA, t1, "add bob")

	// Commit 3: bob revokes alice with until = t1 (so alice's earlier handoffs remain valid).
	t2 := t1.Add(time.Hour)
	require.NoError(t, trust.WriteRevocation(filepath.Join(repoDir, "signers"), "alice/yubikey.pub", t1, "rotated"))
	rev3 := commitSignedAt(t, repoDir, keyB, t2, "revoke alice")

	// Commit 4: bob publishes chart update, signed by bob.
	t3 := t2.Add(time.Hour)
	appFile := filepath.Join(repoDir, "apps", "penpot", "v2.19.5", "r1", "chart.cue")
	require.NoError(t, os.MkdirAll(filepath.Dir(appFile), 0o750))
	require.NoError(t, os.WriteFile(appFile, []byte("package penpot\n"), 0o600))
	rev4 := commitSignedAt(t, repoDir, keyB, t3, "publish penpot v2.19.5/r1")

	// VerifyChain from rev1..rev4 follows alice -> bob + revocation and returns both signers (alice revoked, bob active).
	chainVerified, updated, err := trust.VerifyChain(context.Background(), repoDir, rev1, rev4, initialTrusted, "")
	require.NoError(t, err)
	require.Equal(t, "bob/key1.pub", chainVerified.SignerName)
	require.Equal(t, keyB.signer.Fingerprint, chainVerified.Fingerprint)
	require.Len(t, updated, 2)
	require.True(t, updated[0].Revoked())
	require.Equal(t, t1, updated[0].RevokedAt)
	require.Equal(t, "rotated", updated[0].RevokeReason)
	require.False(t, updated[1].Revoked())
	require.NotEqual(t, rev2, rev3)

	// Direct VerifyCommit on rev4 with old alice-only set fails.
	_, err = trust.VerifyCommit(context.Background(), repoDir, rev4, initialTrusted, "")
	require.ErrorIs(t, err, trust.ErrUntrustedSigner)

	// VerifyRepoAt handles both the single-commit anchor and the full rotation+revocation chain.
	anchorVerified, anchorSigners, err := trust.VerifyRepoAt(context.Background(), repoDir, rev1, "")
	require.NoError(t, err)
	require.Equal(t, "alice/yubikey.pub", anchorVerified.SignerName)
	require.Len(t, anchorSigners, 1)

	repoVerified, repoSigners, err := trust.VerifyRepoAt(context.Background(), repoDir, rev4, "")
	require.NoError(t, err)
	require.Equal(t, "bob/key1.pub", repoVerified.SignerName)
	require.Equal(t, keyB.signer.Fingerprint, repoVerified.Fingerprint)
	require.Len(t, repoSigners, 2)

	// Commit 5: untrusted attacker modifies signers/ to add evil key -> both VerifyChain and VerifyRepoAt reject.
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "evil/key.pub", keyEvil.pubLine))
	revEvil := commitSignedAt(t, repoDir, keyEvil, t3.Add(time.Hour), "hijack signers")
	_, _, err = trust.VerifyChain(context.Background(), repoDir, rev1, revEvil, initialTrusted, "")
	require.ErrorIs(t, err, trust.ErrUntrustedSigner)
	_, _, err = trust.VerifyRepoAt(context.Background(), repoDir, revEvil, "")
	require.ErrorIs(t, err, trust.ErrUntrustedSigner)

	// Unsigned commit fails with ErrUnsignedCommit.
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("unsigned\n"), 0o600))
	gitCmd(t, repoDir, "add", "README.md")
	gitCmd(t, repoDir, "-c", "commit.gpgsign=false", "commit", "-m", "unsigned")
	revUnsigned := gitCmd(t, repoDir, "rev-parse", "HEAD")

	_, err = trust.VerifyCommit(context.Background(), repoDir, revUnsigned, updated, "")
	require.ErrorIs(t, err, trust.ErrUnsignedCommit)
}

func TestRevocationRulesAndAntiBackdating(t *testing.T) {
	keysDir := t.TempDir()
	keyA := generateSSHKey(t, keysDir, "alice")
	keyB := generateSSHKey(t, keysDir, "bob")

	repoDir := initTestRepo(t)
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "alice/key.pub", keyA.pubLine))
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "bob/key.pub", keyB.pubLine))
	revInit := commitSignedAt(t, repoDir, keyA, t0, "init")

	// Historical commit by alice at t0 + 1h (before cutoff t0 + 2h).
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "a.txt"), []byte("1\n"), 0o600))
	revBeforeCutoff := commitSignedAt(t, repoDir, keyA, t0.Add(time.Hour), "before cutoff")

	// Historical commit by alice at t0 + 3h (after cutoff t0 + 2h).
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "b.txt"), []byte("2\n"), 0o600))
	revAfterCutoff := commitSignedAt(t, repoDir, keyA, t0.Add(3*time.Hour), "after cutoff")

	// Bob revokes alice with until = t0 + 2h at t0 + 4h.
	cutoff := t0.Add(2 * time.Hour)
	require.NoError(t, trust.WriteRevocation(filepath.Join(repoDir, "signers"), "alice/key.pub", cutoff, "compromised"))
	revRevoke := commitSignedAt(t, repoDir, keyB, t0.Add(4*time.Hour), "revoke alice")

	finalSigners, err := trust.LoadSignersFromGitTree(context.Background(), repoDir, revRevoke, "")
	require.NoError(t, err)

	// Rule 2: commit <= cutoff passes.
	_, err = trust.VerifyCommit(context.Background(), repoDir, revBeforeCutoff, finalSigners, "")
	require.NoError(t, err)

	// Rule 2: commit > cutoff fails with ErrRevokedSigner.
	_, err = trust.VerifyCommit(context.Background(), repoDir, revAfterCutoff, finalSigners, "")
	require.ErrorIs(t, err, trust.ErrRevokedSigner)

	// Rule 1 (anti-backdating): alice signs a new commit AFTER revocation with forged GIT_COMMITTER_DATE <= cutoff.
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "backdated.txt"), []byte("evil\n"), 0o600))
	revBackdated := commitSignedAt(t, repoDir, keyA, t0.Add(30*time.Minute), "backdated commit")
	_, err = trust.VerifyCommit(context.Background(), repoDir, revBackdated, finalSigners, "")
	require.ErrorIs(t, err, trust.ErrRevokedSigner)

	// Self-revocation commit (signed by the key being revoked) fails with ErrRevokedSigner.
	gitCmd(t, repoDir, "checkout", "-b", "self-revoke", revInit)
	require.NoError(t, trust.WriteRevocation(filepath.Join(repoDir, "signers"), "alice/key.pub", t0, "self"))
	revSelf := commitSignedAt(t, repoDir, keyA, t0.Add(time.Hour), "alice self revokes")

	initSigners, err := trust.LoadSignersFromGitTree(context.Background(), repoDir, revInit, "")
	require.NoError(t, err)
	_, err = trust.VerifyCommit(context.Background(), repoDir, revSelf, initSigners, "")
	require.ErrorIs(t, err, trust.ErrRevokedSigner)
	_, _, err = trust.VerifyChain(context.Background(), repoDir, revInit, revSelf, initSigners, "")
	require.ErrorIs(t, err, trust.ErrRevokedSigner)
}

func TestSplitStrictMonotonicityAndRetroactiveCheck(t *testing.T) {
	keysDir := t.TempDir()
	keyA := generateSSHKey(t, keysDir, "alice")
	keyB := generateSSHKey(t, keysDir, "bob")
	keyRogue := generateSSHKey(t, keysDir, "rogue")

	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	t.Run("tighten and widen within firstRevokeCommitTime", func(t *testing.T) {
		repoDir := initTestRepo(t)
		require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "alice/key.pub", keyA.pubLine))
		require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "bob/key.pub", keyB.pubLine))
		rev1 := commitSignedAt(t, repoDir, keyA, t0, "init")
		initSigners, err := trust.LoadSignersFromGitTree(context.Background(), repoDir, rev1, "")
		require.NoError(t, err)

		// Revoke alice at t0+3h with until = t0+2h.
		firstRevokeAt := t0.Add(3 * time.Hour)
		require.NoError(t, trust.WriteRevocation(filepath.Join(repoDir, "signers"), "alice/key.pub", t0.Add(2*time.Hour), "initial"))
		commitSignedAt(t, repoDir, keyB, firstRevokeAt, "revoke alice")

		// Tighten until earlier to t0+1h -> succeeds.
		require.NoError(t, trust.WriteRevocation(filepath.Join(repoDir, "signers"), "alice/key.pub", t0.Add(time.Hour), "tighter"))
		revTight := commitSignedAt(t, repoDir, keyB, t0.Add(4*time.Hour), "tighten until")
		_, _, err = trust.VerifyChain(context.Background(), repoDir, rev1, revTight, initSigners, "")
		require.NoError(t, err)

		// Widen until later to t0+3h (== firstRevokeCommitTime) -> succeeds.
		require.NoError(t, trust.WriteRevocation(filepath.Join(repoDir, "signers"), "alice/key.pub", firstRevokeAt, "typo fix"))
		revWidenOK := commitSignedAt(t, repoDir, keyB, t0.Add(5*time.Hour), "widen within bound")
		_, _, err = trust.VerifyChain(context.Background(), repoDir, rev1, revWidenOK, initSigners, "")
		require.NoError(t, err)

		// Widen until past firstRevokeCommitTime (t0+3h+1m) -> fails with ErrInvalidRevocation.
		require.NoError(t, trust.WriteRevocation(filepath.Join(repoDir, "signers"), "alice/key.pub", firstRevokeAt.Add(time.Minute), "too late"))
		revWidenBad := commitSignedAt(t, repoDir, keyB, t0.Add(6*time.Hour), "widen past bound")
		_, _, err = trust.VerifyChain(context.Background(), repoDir, rev1, revWidenBad, initSigners, "")
		require.ErrorIs(t, err, trust.ErrInvalidRevocation)
	})

	t.Run("un-revoke, delete pub, and revoke last active signer fail", func(t *testing.T) {
		repoDir := initTestRepo(t)
		require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "alice/key.pub", keyA.pubLine))
		require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "bob/key.pub", keyB.pubLine))
		rev1 := commitSignedAt(t, repoDir, keyA, t0, "init")
		initSigners, err := trust.LoadSignersFromGitTree(context.Background(), repoDir, rev1, "")
		require.NoError(t, err)

		require.NoError(t, trust.WriteRevocation(filepath.Join(repoDir, "signers"), "alice/key.pub", t0, "revoked"))
		revRevoked := commitSignedAt(t, repoDir, keyB, t0.Add(time.Hour), "revoke alice")

		// Branch 1: un-revoke (delete .pub.revoked) -> ErrInvalidRevocation.
		gitCmd(t, repoDir, "checkout", "-b", "unrevoke", revRevoked)
		require.NoError(t, os.Remove(filepath.Join(repoDir, "signers", "alice", "key.pub.revoked")))
		revUnrevoke := commitSignedAt(t, repoDir, keyB, t0.Add(2*time.Hour), "unrevoke alice")
		_, _, err = trust.VerifyChain(context.Background(), repoDir, rev1, revUnrevoke, initSigners, "")
		require.ErrorIs(t, err, trust.ErrInvalidRevocation)

		// Branch 2: delete .pub -> ErrInvalidRevocation.
		gitCmd(t, repoDir, "checkout", "-b", "delete-pub", rev1)
		require.NoError(t, os.Remove(filepath.Join(repoDir, "signers", "alice", "key.pub")))
		revDelPub := commitSignedAt(t, repoDir, keyB, t0.Add(2*time.Hour), "delete alice pub")
		_, _, err = trust.VerifyChain(context.Background(), repoDir, rev1, revDelPub, initSigners, "")
		require.ErrorIs(t, err, trust.ErrInvalidRevocation)

		// Branch 3: emptying signers/ leaves no active signers -> ErrNoSigners.
		gitCmd(t, repoDir, "checkout", "-b", "empty-signers", rev1)
		require.NoError(t, os.RemoveAll(filepath.Join(repoDir, "signers")))
		revEmpty := commitSignedAt(t, repoDir, keyB, t0.Add(2*time.Hour), "empty signers")
		_, _, err = trust.VerifyChain(context.Background(), repoDir, rev1, revEmpty, initSigners, "")
		require.ErrorIs(t, err, trust.ErrNoSigners)
	})

	t.Run("retroactive compromise check blocks rogue key added after cutoff", func(t *testing.T) {
		repoDir := initTestRepo(t)
		require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "alice/key.pub", keyA.pubLine))
		require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "bob/key.pub", keyB.pubLine))
		rev1 := commitSignedAt(t, repoDir, keyA, t0, "init")
		initSigners, err := trust.LoadSignersFromGitTree(context.Background(), repoDir, rev1, "")
		require.NoError(t, err)

		// Compromised alice adds rogue key at t0 + 1h.
		require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "rogue/key.pub", keyRogue.pubLine))
		commitSignedAt(t, repoDir, keyA, t0.Add(time.Hour), "add rogue")

		// Bob revokes alice with until = t0 at t0 + 2h.
		require.NoError(t, trust.WriteRevocation(filepath.Join(repoDir, "signers"), "alice/key.pub", t0, "compromised"))
		revFinal := commitSignedAt(t, repoDir, keyB, t0.Add(2*time.Hour), "revoke alice")

		_, _, err = trust.VerifyChain(context.Background(), repoDir, rev1, revFinal, initSigners, "")
		require.ErrorIs(t, err, trust.ErrRevokedSigner)
		_, _, err = trust.VerifyRepoAt(context.Background(), repoDir, revFinal, "")
		require.ErrorIs(t, err, trust.ErrRevokedSigner)
	})

	t.Run("non-fast-forward history rewrite fails with ErrHistoryRewritten", func(t *testing.T) {
		repoDir := initTestRepo(t)
		require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "alice/key.pub", keyA.pubLine))
		rev1 := commitSignedAt(t, repoDir, keyA, t0, "init")
		initSigners, err := trust.LoadSignersFromGitTree(context.Background(), repoDir, rev1, "")
		require.NoError(t, err)

		require.NoError(t, os.WriteFile(filepath.Join(repoDir, "f1.txt"), []byte("1\n"), 0o600))
		revA := commitSignedAt(t, repoDir, keyA, t0.Add(time.Hour), "branch A")

		gitCmd(t, repoDir, "checkout", "-b", "rewritten", rev1)
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, "f2.txt"), []byte("2\n"), 0o600))
		revB := commitSignedAt(t, repoDir, keyA, t0.Add(2*time.Hour), "branch B")

		_, _, err = trust.VerifyChain(context.Background(), repoDir, revA, revB, initSigners, "")
		require.ErrorIs(t, err, trust.ErrHistoryRewritten)
	})

	t.Run("first-parent signed merge of unsigned side-branch passes", func(t *testing.T) {
		repoDir := initTestRepo(t)
		require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "alice/key.pub", keyA.pubLine))
		rev1 := commitSignedAt(t, repoDir, keyA, t0, "init")
		initSigners, err := trust.LoadSignersFromGitTree(context.Background(), repoDir, rev1, "")
		require.NoError(t, err)

		// Unsigned PR branch touching signers/.
		gitCmd(t, repoDir, "checkout", "-b", "pr-add-bob", rev1)
		require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "bob/key.pub", keyB.pubLine))
		gitCmd(t, repoDir, "add", "-A")
		gitCmd(t, repoDir, "-c", "commit.gpgsign=false", "commit", "-m", "unsigned PR adding bob")

		// Mainline merges with --no-ff -S signed by alice.
		gitCmd(t, repoDir, "checkout", "main")
		ts := t0.Add(time.Hour).Format(time.RFC3339)
		gitCmdEnv(t, repoDir, []string{"GIT_AUTHOR_DATE=" + ts, "GIT_COMMITTER_DATE=" + ts},
			"-c", "gpg.format=ssh",
			"-c", "user.signingkey="+keyA.privPath,
			"-c", "commit.gpgsign=true",
			"merge", "--no-ff", "-S", "pr-add-bob", "-m", "merge PR add bob",
		)
		revMerged := gitCmd(t, repoDir, "rev-parse", "HEAD")

		verified, signers, err := trust.VerifyChain(context.Background(), repoDir, rev1, revMerged, initSigners, "")
		require.NoError(t, err)
		require.Equal(t, keyA.signer.Fingerprint, verified.Fingerprint)
		require.Len(t, signers, 2)

		verified, signers, err = trust.VerifyRepoAt(context.Background(), repoDir, revMerged, "")
		require.NoError(t, err)
		require.Equal(t, keyA.signer.Fingerprint, verified.Fingerprint)
		require.Len(t, signers, 2)
	})
}

func TestRevocationLoadingEdgeCases(t *testing.T) {
	keysDir := t.TempDir()
	keyA := generateSSHKey(t, keysDir, "alice")

	t.Run("duplicate pub key under two paths inherits earliest revocation", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, trust.WriteSigner(dir, "alice/key1.pub", keyA.pubLine))
		require.NoError(t, trust.WriteSigner(dir, "mirror/key1.pub", keyA.pubLine))
		until := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
		require.NoError(t, trust.WriteRevocation(dir, "alice/key1.pub", until, "rotated"))

		loaded, err := trust.LoadSigners(dir)
		require.NoError(t, err)
		require.Len(t, loaded, 2)
		for _, s := range loaded {
			require.True(t, s.Revoked())
			require.Equal(t, until, s.RevokedAt)
			require.Equal(t, "rotated", s.RevokeReason)
		}
	})

	t.Run("orphan .pub.revoked fails with ErrInvalidRevocation", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, trust.WriteRevocation(dir, "ghost/key.pub", time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC), ""))
		_, err := trust.LoadSigners(dir)
		require.ErrorIs(t, err, trust.ErrInvalidRevocation)
	})

	t.Run("non-UTC or malformed timestamp fails with ErrInvalidRevocation", func(t *testing.T) {
		_, _, err := trust.ParseRevocation([]byte("2026-12-08T02:00:00+01:00\n"))
		require.ErrorIs(t, err, trust.ErrInvalidRevocation)

		_, _, err = trust.ParseRevocation([]byte("not-a-timestamp\n"))
		require.ErrorIs(t, err, trust.ErrInvalidRevocation)

		_, _, err = trust.ParseRevocation([]byte("   \n"))
		require.ErrorIs(t, err, trust.ErrInvalidRevocation)
	})
}

func TestSignersStoreCRUD(t *testing.T) {
	keysDir := t.TempDir()
	keyA := generateSSHKey(t, keysDir, "alice")

	dir := trust.SignersDir(t.TempDir(), "github.com/octocompose/charts")
	empty, err := trust.LoadSigners(dir)
	require.NoError(t, err)
	require.Empty(t, empty)

	require.NoError(t, trust.WriteSigner(dir, "alice/key1", keyA.pubLine))
	until := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	require.NoError(t, trust.WriteRevocation(dir, "alice/key1", until, "old"))

	loaded, err := trust.LoadSigners(dir)
	require.NoError(t, err)
	require.Len(t, loaded, 1)
	require.Equal(t, "alice/key1.pub", loaded[0].Name)
	require.Equal(t, keyA.signer.Fingerprint, loaded[0].Fingerprint)
	require.True(t, loaded[0].Revoked())
	require.Equal(t, until, loaded[0].RevokedAt)

	// ReplaceSigners preserves revocations.
	dir2 := t.TempDir()
	require.NoError(t, trust.ReplaceSigners(dir2, loaded))
	reloaded, err := trust.LoadSigners(dir2)
	require.NoError(t, err)
	require.Len(t, reloaded, 1)
	require.True(t, reloaded[0].Revoked())
	require.Equal(t, until, reloaded[0].RevokedAt)

	// Reject path traversal and invalid keys.
	require.Error(t, trust.WriteSigner(dir, "../escape.pub", keyA.pubLine))
	require.Error(t, trust.WriteSigner(dir, "bad.pub", "not-an-ssh-key"))

	// RemoveSigner removes both .pub and .pub.revoked so no orphan remains.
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

	pr, err := trust.FetchGitHubPullRequest(context.Background(), srv.URL, "octocompose/charts", 42, "")
	require.NoError(t, err)
	require.Equal(t, "feat(apps): add myapp v1.0.0/r1", pr.Title)
	require.Equal(t, "open", pr.State)
	require.Equal(t, "main", pr.BaseRef)
	require.Equal(t, "deadbeef1234", pr.HeadSHA)
	require.Equal(t, "contrib", pr.AuthorLogin)
	require.Equal(t, int64(99), pr.AuthorID)

	// Invalid PR ID returns an error.
	_, err = trust.FetchGitHubPullRequest(context.Background(), srv.URL, "octocompose/charts", 0, "")
	require.Error(t, err)
}

func TestVendorModulePrefixChain(t *testing.T) {
	ctx := context.Background()
	repoDir, _, pubLine := testutil.SignedVendorRepo(t, "vendor-repo")
	revHead := runTrustGit(t, repoDir, "rev-parse", "HEAD")

	// Signers load from octo/signers with the vendor prefix, not from the git root.
	signers, err := trust.LoadSignersFromGitTree(ctx, repoDir, revHead, "octo")
	require.NoError(t, err)
	require.Len(t, signers, 1)
	require.Equal(t, "maint/key1.pub", signers[0].Name)
	require.Contains(t, signers[0].Raw, strings.TrimSpace(pubLine))

	rootSigners, err := trust.LoadSignersFromGitTree(ctx, repoDir, revHead, "")
	require.NoError(t, err)
	require.Empty(t, rootSigners)

	// The self-anchored chain verifies with prefix "octo" and fails with "".
	_, anchorSigners, err := trust.VerifyRepoAt(ctx, repoDir, revHead, "octo")
	require.NoError(t, err)
	require.Len(t, anchorSigners, 1)
	_, _, err = trust.VerifyRepoAt(ctx, repoDir, revHead, "")
	require.ErrorIs(t, err, trust.ErrNoSigners)

	// A signed commit that adds signers/ at the GIT ROOT must not affect the
	// octo/signers chain: with prefix "octo" verification still passes, with
	// prefix "" the root signers/ handoff is picked up and rejected.
	evilKey := generateSSHKey(t, t.TempDir(), "evil")
	require.NoError(t, os.MkdirAll(filepath.Join(repoDir, "signers", "evil"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "signers", "evil", "key.pub"), []byte(evilKey.pubLine+"\n"), 0o644))
	runTrustGit(t, repoDir, "add", "-A")
	runTrustGit(t, repoDir, "commit", "-S", "-m", "add root signers (should be ignored)")
	rev2 := runTrustGit(t, repoDir, "rev-parse", "HEAD")

	_, _, err = trust.VerifyRepoAt(ctx, repoDir, rev2, "octo")
	require.NoError(t, err)
	_, _, err = trust.VerifyRepoAt(ctx, repoDir, rev2, "")
	require.Error(t, err)

	// VerifyChain across the two commits works with the vendor prefix.
	_, _, err = trust.VerifyChain(ctx, repoDir, revHead, rev2, signers, "octo")
	require.NoError(t, err)

	// VerifyCommit on the pinned revision works with the prefix.
	verified, err := trust.VerifyCommit(ctx, repoDir, revHead, signers, "octo")
	require.NoError(t, err)
	require.NotEmpty(t, verified.Fingerprint)
}

func runTrustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // executes git CLI
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, string(out))
	return strings.TrimSpace(string(out))
}
