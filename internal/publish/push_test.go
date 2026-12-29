package publish

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/testutil"
)

// TestVerifyLocalSigningKeyRoles covers the role pre-check sentinels: the
// local signing key must hold an active signing/ entry for every requested
// role, and the error names what is missing.
func TestVerifyLocalSigningKeyRoles(t *testing.T) {
	keysDir := t.TempDir()
	privPath, pubLine := testutil.GenSSHKeyPair(t, keysDir, "maint")
	fp := testutil.PubKeyFingerprint(t, pubLine)

	repoDir := t.TempDir()
	testutil.RunGit(t, repoDir, "init", "-b", "main")
	testutil.RunGit(t, repoDir, "config", "user.signingkey", privPath)

	dual := []octogit.Key{
		{Role: "maintainer", UUID: "m", Version: 1, Fingerprint: fp},
		{Role: "signer", UUID: "m", Version: 1, Fingerprint: fp},
	}
	revoked := []octogit.Key{
		{Role: "maintainer", UUID: "m", Version: 1, Fingerprint: fp, Expiry: time.Now().Add(-time.Hour)},
		{Role: "signer", UUID: "m", Version: 1, Fingerprint: fp, Expiry: time.Now().Add(-time.Hour)},
	}
	foreign := []octogit.Key{{Role: "signer", UUID: "x", Version: 1, Fingerprint: "SHA256:foreign"}}

	t.Run("dual key satisfies every role combination", func(t *testing.T) {
		for _, roles := range [][]string{{"signer"}, {"maintainer"}, {"signer", "maintainer"}} {
			got, err := verifyLocalSigningKey(repoDir, dual, roles...)
			require.NoError(t, err)
			require.Equal(t, fp, got)
		}
	})

	t.Run("maintainer-only key is refused for signer", func(t *testing.T) {
		_, err := verifyLocalSigningKey(repoDir, dual[:1], "signer")
		require.ErrorIs(t, err, octogit.ErrUnauthorizedCommit)
		got, err := verifyLocalSigningKey(repoDir, dual[:1], "maintainer")
		require.NoError(t, err)
		require.Equal(t, fp, got)
	})

	t.Run("signer-only key is refused for maintainer", func(t *testing.T) {
		_, err := verifyLocalSigningKey(repoDir, dual[1:], "maintainer")
		require.ErrorIs(t, err, octogit.ErrUnauthorizedStoreEdit)
		got, err := verifyLocalSigningKey(repoDir, dual[1:], "signer")
		require.NoError(t, err)
		require.Equal(t, fp, got)
	})

	t.Run("mixed push needs both roles", func(t *testing.T) {
		_, err := verifyLocalSigningKey(repoDir, dual[:1], "signer", "maintainer")
		require.ErrorIs(t, err, octogit.ErrUnauthorizedCommit)
		_, err = verifyLocalSigningKey(repoDir, dual[1:], "signer", "maintainer")
		require.ErrorIs(t, err, octogit.ErrUnauthorizedStoreEdit)
	})

	t.Run("revoked entry is refused", func(t *testing.T) {
		_, err := verifyLocalSigningKey(repoDir, revoked, "signer")
		require.ErrorIs(t, err, octogit.ErrRevokedSigner)
		_, err = verifyLocalSigningKey(repoDir, revoked, "maintainer")
		require.ErrorIs(t, err, octogit.ErrRevokedSigner)
	})

	t.Run("unlisted key is refused", func(t *testing.T) {
		_, err := verifyLocalSigningKey(repoDir, foreign, "signer")
		require.ErrorIs(t, err, octogit.ErrUntrustedSigner)
	})
}
