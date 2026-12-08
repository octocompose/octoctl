package trust_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/trust"
)

func TestVerifyRepoAll(t *testing.T) {
	keysDir := t.TempDir()
	keyA := generateSSHKey(t, keysDir, "alice")
	keyB := generateSSHKey(t, keysDir, "bob")
	keyEvil := generateSSHKey(t, keysDir, "evil")

	repoDir := initTestRepo(t)
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "alice/key.pub", keyA.pubLine))
	commitSignedAt(t, repoDir, keyA, t0, "initial signers")

	// Commit 2 on a side branch, tagged: signed by alice.
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "side.txt"), []byte("side\n"), 0o600))
	gitCmd(t, repoDir, "checkout", "-b", "feature")
	commitSignedAt(t, repoDir, keyA, t0.Add(time.Hour), "side work")
	gitCmd(t, repoDir, "-c", "tag.gpgsign=false", "tag", "v0.1.0")
	gitCmd(t, repoDir, "checkout", "main")

	// Commit 2 on main: alice adds bob.
	t1 := t0.Add(2 * time.Hour)
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "bob/key.pub", keyB.pubLine))
	commitSignedAt(t, repoDir, keyA, t1, "add bob")

	// Commit 3: bob revokes alice (cutoff t1) and publishes a chart, signed by bob.
	t2 := t1.Add(time.Hour)
	require.NoError(t, trust.WriteRevocation(filepath.Join(repoDir, "signers"), "alice/key.pub", t1, "rotated"))
	commitSignedAt(t, repoDir, keyB, t2, "revoke alice, publish")

	// Whole-repo verification: every commit on main + feature + tag verifies.
	res, err := trust.VerifyRepoAll(context.Background(), repoDir, "")
	require.NoError(t, err)
	require.Equal(t, 4, res.Commits)
	require.GreaterOrEqual(t, res.Refs, 3) // main, feature, tag
	require.Len(t, res.Signers, 2)

	// An unsigned commit anywhere fails the run and names the SHA.
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("unsigned\n"), 0o600))
	gitCmd(t, repoDir, "add", "README.md")
	gitCmd(t, repoDir, "-c", "commit.gpgsign=false", "commit", "-m", "unsigned")
	revUnsigned := gitCmd(t, repoDir, "rev-parse", "HEAD")

	_, err = trust.VerifyRepoAll(context.Background(), repoDir, "")
	require.ErrorIs(t, err, trust.ErrUnsignedCommit)
	require.ErrorContains(t, err, revUnsigned)

	// A commit signed by an untrusted key fails with the SHA.
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "evil.txt"), []byte("evil\n"), 0o600))
	revEvil := commitSignedAt(t, repoDir, keyEvil, t2.Add(time.Hour), "evil")
	_, err = trust.VerifyRepoAll(context.Background(), repoDir, "")
	require.ErrorIs(t, err, trust.ErrUntrustedSigner)
	require.ErrorContains(t, err, revEvil)
}

func TestVerifyRepoAllRevocationCutoff(t *testing.T) {
	keysDir := t.TempDir()
	keyA := generateSSHKey(t, keysDir, "alice")
	keyB := generateSSHKey(t, keysDir, "bob")

	repoDir := initTestRepo(t)
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "alice/key.pub", keyA.pubLine))
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "bob/key.pub", keyB.pubLine))
	commitSignedAt(t, repoDir, keyA, t0, "initial signers")

	// Historical commit before the cutoff: must pass whole-repo verification.
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "a.txt"), []byte("1\n"), 0o600))
	commitSignedAt(t, repoDir, keyA, t0.Add(time.Hour), "before cutoff")

	// Bob revokes alice with cutoff t0+2h (signed by bob, not the revoked key).
	t2 := t0.Add(2 * time.Hour)
	require.NoError(t, trust.WriteRevocation(filepath.Join(repoDir, "signers"), "alice/key.pub", t2, "rotated"))
	commitSignedAt(t, repoDir, keyB, t2, "revoke alice")

	res, err := trust.VerifyRepoAll(context.Background(), repoDir, "")
	require.NoError(t, err)
	require.Equal(t, 3, res.Commits)

	// A commit signed by alice after the cutoff fails, naming the SHA.
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "b.txt"), []byte("2\n"), 0o600))
	revAfter := commitSignedAt(t, repoDir, keyA, t2.Add(time.Hour), "after cutoff")
	_, err = trust.VerifyRepoAll(context.Background(), repoDir, "")
	require.ErrorIs(t, err, trust.ErrRevokedSigner)
	require.ErrorContains(t, err, revAfter)
}
