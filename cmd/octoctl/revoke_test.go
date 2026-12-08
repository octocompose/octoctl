package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/testutil"
	"github.com/octocompose/octoctl/internal/trust"
)

func runGitAt(t *testing.T, dir string, at time.Time, args ...string) string {
	t.Helper()
	ts := at.UTC().Format(time.RFC3339)
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_DATE="+ts,
		"GIT_COMMITTER_DATE="+ts,
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v failed: %s", args, string(out))
	return strings.TrimSpace(string(out))
}

func TestOctoChartSignersRevoke(t *testing.T) {
	keysDir := t.TempDir()
	alicePriv, alicePub := testutil.GenSSHKeyPair(t, keysDir, "alice")
	bobPriv, bobPub := testutil.GenSSHKeyPair(t, keysDir, "bob")

	aliceSigner, err := trust.ParseSigner("alice/yubikey.pub", []byte(alicePub))
	require.NoError(t, err)

	repoDir := t.TempDir()
	testutil.RunGit(t, repoDir, "init", "-b", "main")
	testutil.RunGit(t, repoDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, repoDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, repoDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, repoDir, "config", "user.signingkey", alicePriv)

	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(t, os.MkdirAll(filepath.Join(repoDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "cue.mod", "module.cue"),
		[]byte("module: \"example.com/team/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "alice/yubikey.pub", alicePub))
	testutil.RunGit(t, repoDir, "add", "-A")
	runGitAt(t, repoDir, t0, "commit", "-S", "-m", "init alice")

	// Reject revoking last active signer.
	_, err = runOctoCmd(t, repoDir, "", "chart", "signers", "revoke", "--no-commit", "alice/yubikey.pub")
	require.ErrorIs(t, err, trust.ErrNoSigners)

	// Alice adds Bob at t1.
	t1 := t0.Add(time.Hour)
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "bob/key1.pub", bobPub))
	testutil.RunGit(t, repoDir, "add", "-A")
	runGitAt(t, repoDir, t1, "commit", "-S", "-m", "add bob")
	handoffSHA := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

	// Alice publishes a compromised release at t2 = t1 + 2h.
	t2 := t1.Add(2 * time.Hour)
	commitChartVersion(t, repoDir, "apps", "badapp", "v1.0.0", "r1", "1.0.0")
	testutil.RunGit(t, repoDir, "add", "-A")
	runGitAt(t, repoDir, t2, "commit", "-S", "-m", "publish badapp")
	badCommitSHA := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

	// Reject revoking own active signing key (local signingkey is still alice).
	_, err = runOctoCmd(t, repoDir, "", "chart", "signers", "revoke", "--until", t1.Format(time.RFC3339), "alice/yubikey.pub")
	require.ErrorIs(t, err, trust.ErrRevokedSigner)

	// Switch local signing key to Bob.
	testutil.RunGit(t, repoDir, "config", "user.signingkey", bobPriv)

	// Reject future --until.
	future := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	_, err = runOctoCmd(t, repoDir, "", "chart", "signers", "revoke", "--until", future, "alice/yubikey.pub")
	require.ErrorIs(t, err, trust.ErrInvalidRevocation)

	// Reject --until earlier than alice's signers/ handoff commit (reporting exact SHA and min timestamp).
	tooEarly := t1.Add(-time.Minute).Format(time.RFC3339)
	_, err = runOctoCmd(t, repoDir, "", "chart", "signers", "revoke", "--until", tooEarly, "alice/yubikey.pub")
	require.ErrorIs(t, err, trust.ErrInvalidRevocation)
	require.Contains(t, err.Error(), handoffSHA)
	require.Contains(t, err.Error(), t1.Format(time.RFC3339))

	// --dry-run prints impact summary (valid/invalidated counts + release path) and writes nothing.
	out, err := runOctoCmd(t, repoDir, "", "chart", "signers", "revoke",
		"--dry-run", "--until", t1.Format(time.RFC3339), "--reason", "compromised", "alice/yubikey")
	require.NoError(t, err)
	require.Contains(t, out, "historical commits valid (<= until): 2")
	require.Contains(t, out, "commits invalidated (> until): 1")
	require.Contains(t, out, badCommitSHA)
	require.Contains(t, out, "release apps/badapp/v1.0.0/r1")
	require.NoFileExists(t, filepath.Join(repoDir, "signers", "alice", "yubikey.pub.revoked"))

	// --no-commit writes .pub.revoked without creating a commit.
	headBefore := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")
	_, err = runOctoCmd(t, repoDir, "", "chart", "signers", "revoke",
		"--no-commit", "--until", t1.Format(time.RFC3339), "--reason", "compromised", aliceSigner.Fingerprint)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(repoDir, "signers", "alice", "yubikey.pub.revoked"))
	require.Equal(t, headBefore, testutil.RunGit(t, repoDir, "rev-parse", "HEAD"))
	require.NoError(t, os.Remove(filepath.Join(repoDir, "signers", "alice", "yubikey.pub.revoked")))

	// Full revoke by fingerprint writes .pub.revoked and creates an SSH-signed commit.
	out, err = runOctoCmd(t, repoDir, "", "chart", "signers", "revoke",
		"--until", t1.Format(time.RFC3339), "--reason", "rotated", aliceSigner.Fingerprint)
	require.NoError(t, err)
	require.Contains(t, out, "committed chore(signers): revoke alice/yubikey.pub until "+t1.Format(time.RFC3339))

	revHead := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")
	require.NotEqual(t, headBefore, revHead)

	// VerifyRepoAt passes on the resulting commit.
	_, signers, err := trust.VerifyRepoAt(t.Context(), repoDir, revHead, "")
	require.NoError(t, err)
	require.Len(t, signers, 2)
	require.True(t, signers[0].Revoked())
	require.Equal(t, t1, signers[0].RevokedAt)
	require.Equal(t, "rotated", signers[0].RevokeReason)
}

func TestOctoPullSignersHashAndRevocation(t *testing.T) {
	keysDir := t.TempDir()
	alicePriv, alicePub := testutil.GenSSHKeyPair(t, keysDir, "alice")
	bobPriv, bobPub := testutil.GenSSHKeyPair(t, keysDir, "bob")

	remoteDir := t.TempDir()
	testutil.RunGit(t, remoteDir, "init", "-b", "main")
	testutil.RunGit(t, remoteDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, remoteDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, remoteDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, remoteDir, "config", "user.signingkey", alicePriv)

	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(t, os.MkdirAll(filepath.Join(remoteDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(remoteDir, "cue.mod", "module.cue"),
		[]byte("module: \"example.com/team/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	require.NoError(t, trust.WriteSigner(filepath.Join(remoteDir, "signers"), "alice/key1.pub", alicePub))
	commitChartVersion(t, remoteDir, "apps", "demo", "v1.0.0", "r1", "1.0.0")
	testutil.RunGit(t, remoteDir, "add", "-A")
	runGitAt(t, remoteDir, t0, "commit", "-S", "-m", "v1.0.0/r1")
	rev1 := testutil.RunGit(t, remoteDir, "rev-parse", "HEAD")

	// Existing deployment without signers-hash heals on pull even when revision is unchanged.
	deployDir, cacheDir, globalCfg := setupPullDeployment(t, remoteDir, alicePub, rev1)
	require.NoError(t, trust.ReplaceSigners(trust.SignersDir(deployDir, testChartsRepo), []trust.Signer{
		{Name: "alice/key1.pub", Raw: alicePub},
	}))

	out, err := runOctoCmd(t, deployDir, globalCfg, "pull", "--cache-dir", cacheDir)
	require.NoError(t, err)
	require.Contains(t, out, "signers synced")

	pin, err := git.ReadSourcePin(deployDir, testChartsRepo)
	require.NoError(t, err)
	require.Len(t, pin.SignersHash, 40)

	// Record signer file modtime; next pull with unchanged signers-hash must NOT rewrite signers/.
	signerPath := filepath.Join(trust.SignersDir(deployDir, testChartsRepo), "alice", "key1.pub")
	oldTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(signerPath, oldTime, oldTime))

	out, err = runOctoCmd(t, deployDir, globalCfg, "pull", "--cache-dir", cacheDir)
	require.NoError(t, err)
	require.NotContains(t, out, "signers synced")
	info, err := os.Stat(signerPath)
	require.NoError(t, err)
	require.Equal(t, oldTime, info.ModTime().UTC())

	// Alice adds Bob at t1, Bob revokes Alice with until = t1 at t2.
	t1 := t0.Add(time.Hour)
	require.NoError(t, trust.WriteSigner(filepath.Join(remoteDir, "signers"), "bob/key1.pub", bobPub))
	testutil.RunGit(t, remoteDir, "add", "-A")
	runGitAt(t, remoteDir, t1, "commit", "-S", "-m", "add bob")

	t2 := t1.Add(time.Hour)
	testutil.RunGit(t, remoteDir, "config", "user.signingkey", bobPriv)
	require.NoError(t, trust.WriteRevocation(filepath.Join(remoteDir, "signers"), "alice/key1.pub", t1, "rotated"))
	testutil.RunGit(t, remoteDir, "add", "-A")
	runGitAt(t, remoteDir, t2, "commit", "-S", "-m", "revoke alice")
	revRevoked := testutil.RunGit(t, remoteDir, "rev-parse", "HEAD")

	// Pull syncs both bob/key1.pub and alice/key1.pub.revoked and updates signers-hash.
	out, err = runOctoCmd(t, deployDir, globalCfg, "pull", "--cache-dir", cacheDir)
	require.NoError(t, err)
	require.Contains(t, out, "signers synced")
	require.FileExists(t, filepath.Join(trust.SignersDir(deployDir, testChartsRepo), "bob", "key1.pub"))
	require.FileExists(t, filepath.Join(trust.SignersDir(deployDir, testChartsRepo), "alice", "key1.pub.revoked"))

	pinAfter, err := git.ReadSourcePin(deployDir, testChartsRepo)
	require.NoError(t, err)
	require.Equal(t, revRevoked, pinAfter.Revision)
	require.NotEqual(t, pin.SignersHash, pinAfter.SignersHash)

	// octo verify on rev1 (signed by alice at t0 <= t1) passes with the synced revoked signer set.
	require.NoError(t, git.WriteSourcePin(deployDir, testChartsRepo, git.SourcePin{
		URL:         pinAfter.URL,
		Branch:      pinAfter.Branch,
		Revision:    rev1,
		SignersHash: pinAfter.SignersHash,
	}))
	_, err = runOctoCmd(t, deployDir, globalCfg, "verify", "--cache-dir", cacheDir)
	require.NoError(t, err)

	// Restore pin to revRevoked, then have revoked alice push a backdated commit -> pull MUST reject.
	require.NoError(t, git.WriteSourcePin(deployDir, testChartsRepo, pinAfter))
	testutil.RunGit(t, remoteDir, "config", "user.signingkey", alicePriv)
	commitChartVersion(t, remoteDir, "apps", "demo", "v9.0.0", "r1", "9.0.0")
	testutil.RunGit(t, remoteDir, "add", "-A")
	runGitAt(t, remoteDir, t0.Add(30*time.Minute), "commit", "-S", "-m", "backdated by revoked alice")

	_, err = runOctoCmd(t, deployDir, globalCfg, "pull", "--cache-dir", cacheDir)
	require.ErrorIs(t, err, trust.ErrRevokedSigner)
}

func TestOctoInitVerifiesFullChainAndWritesSignersHash(t *testing.T) {
	keysDir := t.TempDir()
	alicePriv, alicePub := testutil.GenSSHKeyPair(t, keysDir, "alice")
	bobPriv, bobPub := testutil.GenSSHKeyPair(t, keysDir, "bob")

	// Build a repo where commit 1 is signed by alice, commit 2 deletes alice's .pub (broken chain!),
	// and HEAD (commit 3) is signed by bob. VerifyRepoAt MUST reject even though HEAD alone is signed.
	badRepo := t.TempDir()
	testutil.RunGit(t, badRepo, "init", "-b", "main")
	testutil.RunGit(t, badRepo, "config", "user.name", "Maintainer")
	testutil.RunGit(t, badRepo, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, badRepo, "config", "gpg.format", "ssh")
	testutil.RunGit(t, badRepo, "config", "user.signingkey", alicePriv)

	require.NoError(t, os.MkdirAll(filepath.Join(badRepo, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(badRepo, "cue.mod", "module.cue"),
		[]byte("module: \"example.com/team/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	require.NoError(t, trust.WriteSigner(filepath.Join(badRepo, "signers"), "alice/key1.pub", alicePub))
	testutil.RunGit(t, badRepo, "add", "-A")
	testutil.RunGit(t, badRepo, "commit", "-S", "-m", "init")

	require.NoError(t, trust.WriteSigner(filepath.Join(badRepo, "signers"), "bob/key1.pub", bobPub))
	require.NoError(t, trust.RemoveSigner(filepath.Join(badRepo, "signers"), "alice"))
	testutil.RunGit(t, badRepo, "add", "-A")
	testutil.RunGit(t, badRepo, "commit", "-S", "-m", "illegal delete of alice pub")

	testutil.RunGit(t, badRepo, "config", "user.signingkey", bobPriv)
	commitChartVersion(t, badRepo, "apps", "demo", "v1.0.0", "r1", "1.0.0")
	testutil.RunGit(t, badRepo, "add", "-A")
	testutil.RunGit(t, badRepo, "commit", "-S", "-m", "v1.0.0/r1")

	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      "+testChartsRepo+": "+badRepo+"\n"), 0o600))

	_, err := runOctoCmd(t, t.TempDir(), globalCfg, "init", "--yes", "--cache-dir", t.TempDir(),
		"--format", "yaml", "--target", "default@docker", testChartsRepo+"/apps/demo", t.TempDir())
	require.ErrorIs(t, err, trust.ErrInvalidRevocation)
}

func TestOctoChartPushRejectsRevokedLocalKey(t *testing.T) {
	keysDir := t.TempDir()
	alicePriv, alicePub := testutil.GenSSHKeyPair(t, keysDir, "alice")
	_, bobPub := testutil.GenSSHKeyPair(t, keysDir, "bob")

	repoDir := t.TempDir()
	testutil.RunGit(t, repoDir, "init", "-b", "main")
	testutil.RunGit(t, repoDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, repoDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, repoDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, repoDir, "config", "user.signingkey", alicePriv)

	require.NoError(t, os.MkdirAll(filepath.Join(repoDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "cue.mod", "module.cue"),
		[]byte("module: \"example.com/team/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "alice/key1.pub", alicePub))
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "bob/key1.pub", bobPub))
	require.NoError(t, trust.WriteRevocation(filepath.Join(repoDir, "signers"), "alice/key1.pub", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "revoked"))

	writeDemoChartVersion(t, repoDir, "v1.0.0/r1", "1.0.0", "", "")

	_, err := runOctoCmd(t, repoDir, "", "chart", "push", "--dry-run", filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r1"))
	require.ErrorIs(t, err, trust.ErrRevokedSigner)
}
