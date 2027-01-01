package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/octocompose/octoctl/internal/shared"

	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/testutil"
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

// writeExpiry writes an expiry file for a key in signing/ format.
func writeExpiry(t *testing.T, repoDir string, role string, keyUUID string, until time.Time, reason string) {
	t.Helper()
	expiryPath := filepath.Join(repoDir, "signing", role, keyUUID, "1", "expiry")
	content := until.UTC().Truncate(time.Second).Format(time.RFC3339) + "\n"
	if reason != "" {
		content += reason + "\n"
	}
	require.NoError(t, os.WriteFile(expiryPath, []byte(content), 0o644))
}

func TestOctoChartSignersRevoke(t *testing.T) {
	keysDir := t.TempDir()
	alicePriv, alicePub := testutil.GenSSHKeyPair(t, keysDir, "alice")
	bobPriv, bobPub := testutil.GenSSHKeyPair(t, keysDir, "bob")

	aliceFingerprint := testutil.PubKeyFingerprint(t, alicePub)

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
	aliceUUID := testutil.WriteDualSigningKey(t, repoDir, alicePub)
	testutil.RunGit(t, repoDir, "add", "-A")
	runGitAt(t, repoDir, t0, "commit", "-S", "-m", "init alice")

	// Reject revoking last active signer.
	_, err := runOctoCmd(t, repoDir, "", "chart", "revoke", "--no-commit", aliceFingerprint)
	require.ErrorIs(t, err, octogit.ErrNoKeys)

	// Alice adds Bob at t1.
	t1 := t0.Add(time.Hour)
	testutil.WriteDualSigningKey(t, repoDir, bobPub)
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
	_, err = runOctoCmd(t, repoDir, "", "chart", "revoke", "--until", t1.Format(time.RFC3339), aliceFingerprint)
	require.ErrorIs(t, err, octogit.ErrRevokedSigner)

	// Switch local signing key to Bob.
	testutil.RunGit(t, repoDir, "config", "user.signingkey", bobPriv)

	// Reject future --until.
	future := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	_, err = runOctoCmd(t, repoDir, "", "chart", "revoke", "--until", future, aliceFingerprint)
	require.ErrorIs(t, err, octogit.ErrInvalidRevocation)

	// Reject --until earlier than alice's signing/ handoff commit.
	tooEarly := t1.Add(-time.Minute).Format(time.RFC3339)
	_, err = runOctoCmd(t, repoDir, "", "chart", "revoke", "--until", tooEarly, aliceFingerprint)
	require.ErrorIs(t, err, octogit.ErrInvalidRevocation)
	require.Contains(t, err.Error(), handoffSHA)
	require.Contains(t, err.Error(), t1.Format(time.RFC3339))

	// --dry-run prints impact summary and writes nothing.
	out, err := runOctoCmd(t, repoDir, "", "chart", "revoke",
		"--dry-run", "--until", t1.Format(time.RFC3339), "--reason", "compromised", aliceFingerprint)
	require.NoError(t, err)
	require.Contains(t, out, "historical commits valid (<= until): 2")
	require.Contains(t, out, "commits invalidated (> until): 1")
	require.Contains(t, out, badCommitSHA)
	require.Contains(t, out, "release apps/badapp/v1.0.0/r1")
	require.NoFileExists(t, filepath.Join(repoDir, "signing", "maintainer", aliceUUID, "1", "expiry"))

	// --no-commit writes expiry without creating a commit.
	headBefore := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")
	_, err = runOctoCmd(t, repoDir, "", "chart", "revoke",
		"--no-commit", "--until", t1.Format(time.RFC3339), "--reason", "compromised", aliceFingerprint)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(repoDir, "signing", "maintainer", aliceUUID, "1", "expiry"))
	require.Equal(t, headBefore, testutil.RunGit(t, repoDir, "rev-parse", "HEAD"))
	require.NoError(t, os.Remove(filepath.Join(repoDir, "signing", "maintainer", aliceUUID, "1", "expiry")))

	// Full revoke by fingerprint writes expiry and creates an SSH-signed commit.
	out, err = runOctoCmd(t, repoDir, "", "chart", "revoke",
		"--until", t1.Format(time.RFC3339), "--reason", "rotated", aliceFingerprint)
	require.NoError(t, err)
	require.Contains(t, out, "committed chore(signing): revoke")

	revHead := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")
	require.NotEqual(t, headBefore, revHead)

	// badapp was signed after the cutoff, so the chain is rejected.
	cfg := octogit.Config{Dir: repoDir}
	_, err = octogit.Verify(t.Context(), cfg, "", revHead)
	require.ErrorIs(t, err, octogit.ErrRevokedSigner)
	require.ErrorContains(t, err, badCommitSHA)
	keys, err := octogit.LoadKeys(t.Context(), cfg, revHead)
	require.NoError(t, err)
	require.Len(t, keys, 4)
	var aliceKey *octogit.Key
	for i := range keys {
		if keys[i].Fingerprint == aliceFingerprint {
			aliceKey = &keys[i]
			break
		}
	}
	require.NotNil(t, aliceKey)
	require.True(t, aliceKey.Revoked(t1))
	require.Equal(t, t1.UTC().Truncate(time.Second), aliceKey.Expiry.UTC().Truncate(time.Second))
	require.Equal(t, "rotated", aliceKey.RevokeReason)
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
	testutil.WriteDualSigningKey(t, remoteDir, alicePub)
	commitChartVersion(t, remoteDir, "apps", "demo", "v1.0.0", "r1", "1.0.0")
	testutil.RunGit(t, remoteDir, "add", "-A")
	runGitAt(t, remoteDir, t0, "commit", "-S", "-m", "v1.0.0/r1")
	rev1 := testutil.RunGit(t, remoteDir, "rev-parse", "HEAD")

	// Set up deployment with pin including SignersHash.
	deployDir, cacheDir, globalCfg := setupPullDeployment(t, remoteDir, rev1)

	_, err := runOctoCmd(t, deployDir, globalCfg, "pull", "--cache-dir", cacheDir)
	require.NoError(t, err)

	pin, err := shared.ReadSourcePin(deployDir, testChartsRepo)
	require.NoError(t, err)
	require.Len(t, string(pin.SignersHash), 40)

	// Alice adds Bob at t1, Bob revokes Alice with until = t1 at t2.
	t1 := t0.Add(time.Hour)
	bobUUID := testutil.WriteDualSigningKey(t, remoteDir, bobPub)
	_ = bobUUID
	testutil.RunGit(t, remoteDir, "add", "-A")
	runGitAt(t, remoteDir, t1, "commit", "-S", "-m", "add bob")

	t2 := t1.Add(time.Hour)
	testutil.RunGit(t, remoteDir, "config", "user.signingkey", bobPriv)
	// Write expiry for alice's key.
	aliceUUID := findKeyUUID(t, remoteDir, testutil.PubKeyFingerprint(t, alicePub))
	writeExpiry(t, remoteDir, "maintainer", aliceUUID, t1, "rotated")
	writeExpiry(t, remoteDir, "signer", aliceUUID, t1, "rotated")
	testutil.RunGit(t, remoteDir, "add", "-A")
	runGitAt(t, remoteDir, t2, "commit", "-S", "-m", "revoke alice")
	revRevoked := testutil.RunGit(t, remoteDir, "rev-parse", "HEAD")

	// Pull updates the pin with new revision and signers-hash.
	_, err = runOctoCmd(t, deployDir, globalCfg, "pull", "--cache-dir", cacheDir)
	require.NoError(t, err)

	pinAfter, err := shared.ReadSourcePin(deployDir, testChartsRepo)
	require.NoError(t, err)
	require.Equal(t, revRevoked, pinAfter.Revision)
	require.NotEqual(t, pin.SignersHash, pinAfter.SignersHash)

	// Verify at the revoked pin passes: alice's historical commits (<= until)
	// remain valid under the revocation.
	_, err = runOctoCmd(t, deployDir, globalCfg, "verify", "--cache-dir", cacheDir)
	require.NoError(t, err)

	// Have revoked alice push a backdated commit -> pull MUST reject.
	testutil.RunGit(t, remoteDir, "config", "user.signingkey", alicePriv)
	commitChartVersion(t, remoteDir, "apps", "demo", "v9.0.0", "r1", "9.0.0")
	testutil.RunGit(t, remoteDir, "add", "-A")
	runGitAt(t, remoteDir, t0.Add(30*time.Minute), "commit", "-S", "-m", "backdated by revoked alice")

	_, err = runOctoCmd(t, deployDir, globalCfg, "pull", "--cache-dir", cacheDir)
	require.ErrorIs(t, err, octogit.ErrRevokedSigner)
}

// findKeyUUID finds the UUID of a key by fingerprint in the signing/ directory.
func findKeyUUID(t *testing.T, repoDir string, fingerprint string) string {
	t.Helper()
	cfg := octogit.Config{Dir: repoDir}
	keys, err := octogit.LoadKeys(t.Context(), cfg, "HEAD")
	require.NoError(t, err)
	for _, k := range keys {
		if k.Fingerprint == fingerprint {
			return k.UUID
		}
	}
	t.Fatalf("key with fingerprint %s not found", fingerprint)
	return ""
}

func TestOctoInitVerifiesFullChainAndWritesSignersHash(t *testing.T) {
	testutil.GitIdentity(t)
	keysDir := t.TempDir()
	alicePriv, alicePub := testutil.GenSSHKeyPair(t, keysDir, "alice")
	bobPriv, bobPub := testutil.GenSSHKeyPair(t, keysDir, "bob")

	// Build a repo where commit 1 is signed by alice, commit 2 removes alice's key
	// (broken chain - monotonicity violation), and HEAD is signed by bob.
	badRepo := t.TempDir()
	testutil.RunGit(t, badRepo, "init", "-b", "main")
	testutil.RunGit(t, badRepo, "config", "user.name", "Maintainer")
	testutil.RunGit(t, badRepo, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, badRepo, "config", "gpg.format", "ssh")
	testutil.RunGit(t, badRepo, "config", "user.signingkey", alicePriv)

	require.NoError(t, os.MkdirAll(filepath.Join(badRepo, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(badRepo, "cue.mod", "module.cue"),
		[]byte("module: \"example.com/team/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	aliceUUID := testutil.WriteDualSigningKey(t, badRepo, alicePub)
	testutil.RunGit(t, badRepo, "add", "-A")
	testutil.RunGit(t, badRepo, "commit", "-S", "-m", "init")

	testutil.WriteDualSigningKey(t, badRepo, bobPub)
	// Illegally remove alice's key (monotonicity violation).
	require.NoError(t, os.RemoveAll(filepath.Join(badRepo, "signing", "maintainer", aliceUUID)))
	testutil.RunGit(t, badRepo, "add", "-A")
	testutil.RunGit(t, badRepo, "commit", "-S", "-m", "illegal delete of alice key")

	testutil.RunGit(t, badRepo, "config", "user.signingkey", bobPriv)
	commitChartVersion(t, badRepo, "apps", "demo", "v1.0.0", "r1", "1.0.0")
	testutil.RunGit(t, badRepo, "add", "-A")
	testutil.RunGit(t, badRepo, "commit", "-S", "-m", "v1.0.0/r1")

	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      "+testChartsRepo+": "+badRepo+"\n"), 0o600))

	_, err := runOctoCmd(t, t.TempDir(), globalCfg, "init", "--yes", "--cache-dir", t.TempDir(),
		"--format", "yaml", "--target", "default@docker", testChartsRepo+"/apps/demo", t.TempDir())
	require.ErrorIs(t, err, octogit.ErrInvalidRevocation)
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
	aliceUUID := testutil.WriteDualSigningKey(t, repoDir, alicePub)
	testutil.WriteDualSigningKey(t, repoDir, bobPub)
	writeExpiry(t, repoDir, "signer", aliceUUID, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "revoked")
	writeExpiry(t, repoDir, "maintainer", aliceUUID, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "revoked")

	writeDemoChartVersion(t, repoDir, "v1.0.0/r1", "1.0.0", "", "")

	_, err := runOctoCmd(t, repoDir, "", "chart", "push", "--dry-run", filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r1"))
	require.ErrorIs(t, err, octogit.ErrRevokedSigner)
}

// TestOctoChartRevokeRefusesSignerOnlyKey covers the revoke pre-check: a
// revocation commit is a store edit, so the local key needs an active
// maintainer entry, not just any active entry.
func TestOctoChartRevokeRefusesSignerOnlyKey(t *testing.T) {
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
	testutil.WriteDualSigningKey(t, repoDir, alicePub)
	testutil.WriteDualSigningKey(t, repoDir, bobPub)
	testutil.RunGit(t, repoDir, "add", "-A")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "init")

	// The local key loses its maintainer entry (uncommitted; the pre-check
	// reads the working-tree store).
	require.NoError(t, os.RemoveAll(filepath.Join(repoDir, "signing", "maintainer")))
	_, err := runOctoCmd(t, repoDir, "", "chart", "revoke", "--dry-run", testutil.PubKeyFingerprint(t, bobPub))
	require.ErrorIs(t, err, octogit.ErrUnauthorizedStoreEdit)
}
