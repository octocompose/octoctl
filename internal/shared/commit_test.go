package shared_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	octogit "github.com/octocompose/octo/git"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/testutil"
)

func writeCompose(t *testing.T, dir string, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(content), 0o600))
}

func TestSignedDeploymentHistory(t *testing.T) {
	tests := []struct {
		name    string
		tamper  func(t *testing.T, dir string, pubLine string)
		wantErr error
		// headPasses marks what only the full check finds.
		headPasses bool
	}{
		{name: "valid", tamper: func(t *testing.T, dir string, _ string) {
			t.Helper()
			writeCompose(t, dir, "name: changed\n")
			testutil.RunGit(t, dir, "commit", "-S", "-am", "signed")
		}},
		{name: "unsigned commit", tamper: func(t *testing.T, dir string, _ string) {
			t.Helper()
			writeCompose(t, dir, "name: changed\n")
			testutil.RunGit(t, dir, "commit", "--no-gpg-sign", "-am", "unsigned")
		}, wantErr: octogit.ErrUnsignedCommit},
		{name: "revoked key", tamper: func(t *testing.T, dir string, pubLine string) {
			t.Helper()
			ctx := t.Context()
			priv, otherPub := testutil.GenSSHKeyPair(t, t.TempDir(), "other")
			testutil.WriteDualSigningKey(t, dir, otherPub)
			testutil.RunGit(t, dir, "add", "-A")
			testutil.RunGit(t, dir, "commit", "-S", "-m", "add key")
			testutil.RunGit(t, dir, "config", "user.signingkey", priv)
			testutil.RevokeKey(t, dir, testutil.PubKeyFingerprint(t, pubLine), time.Now().Add(time.Second), "lost")
			require.NoError(t, octogit.StageAll(ctx, dir))
			testutil.RunGit(t, dir, "commit", "-S", "-m", "revoke key")
			require.NoError(t, shared.VerifyDeployment(ctx, dir))
			_, err := shared.VerifyDeploymentHead(ctx, dir)
			require.NoError(t, err)

			testutil.RunGit(t, dir, "config", "--unset", "user.signingkey")
			t.Setenv("GIT_COMMITTER_DATE", time.Now().Add(time.Minute).Format(time.RFC3339))
			testutil.RunGit(t, dir, "commit", "-S", "--allow-empty", "-m", "signed with the revoked key")
		}, wantErr: octogit.ErrRevokedSigner},
		{name: "stranger adds their own key", tamper: func(t *testing.T, dir string, _ string) {
			t.Helper()
			priv, pub := testutil.GenSSHKeyPair(t, t.TempDir(), "stranger")
			testutil.WriteDualSigningKey(t, dir, pub)
			testutil.RunGit(t, dir, "config", "user.signingkey", priv)
			testutil.RunGit(t, dir, "add", "-A")
			testutil.RunGit(t, dir, "commit", "-S", "-m", "add my key")
		}, wantErr: octogit.ErrUntrustedSigner},
		{name: "stranger signs on top of their own key", tamper: func(t *testing.T, dir string, _ string) {
			t.Helper()
			priv, pub := testutil.GenSSHKeyPair(t, t.TempDir(), "stranger")
			testutil.WriteDualSigningKey(t, dir, pub)
			testutil.RunGit(t, dir, "config", "user.signingkey", priv)
			testutil.RunGit(t, dir, "add", "-A")
			testutil.RunGit(t, dir, "commit", "-S", "-m", "add my key")
			testutil.RunGit(t, dir, "commit", "-S", "--allow-empty", "-m", "next")
		}, wantErr: octogit.ErrUntrustedSigner, headPasses: true},
		{name: "older unsigned commit", tamper: func(t *testing.T, dir string, _ string) {
			t.Helper()
			testutil.RunGit(t, dir, "commit", "--no-gpg-sign", "--allow-empty", "-m", "unsigned")
			testutil.RunGit(t, dir, "commit", "-S", "--allow-empty", "-m", "signed")
		}, wantErr: octogit.ErrUnsignedCommit, headPasses: true},
		{name: "signing deleted two commits ago", tamper: func(t *testing.T, dir string, _ string) {
			t.Helper()
			testutil.RunGit(t, dir, "rm", "-rq", shared.SigningDir)
			testutil.RunGit(t, dir, "commit", "-S", "-m", "drop signing")
			testutil.RunGit(t, dir, "commit", "-S", "--allow-empty", "-m", "next")
		}, wantErr: octogit.ErrNoKeys, headPasses: true},
		{name: "signing deleted in a commit", tamper: func(t *testing.T, dir string, _ string) {
			t.Helper()
			testutil.RunGit(t, dir, "rm", "-rq", shared.SigningDir)
			testutil.RunGit(t, dir, "commit", "-S", "-m", "drop signing")
			require.NoDirExists(t, filepath.Join(dir, shared.SigningDir))
		}, wantErr: octogit.ErrNoKeys},
		{name: "signing deleted on disk after an unsigned commit", tamper: func(t *testing.T, dir string, _ string) {
			t.Helper()
			testutil.RunGit(t, dir, "commit", "--no-gpg-sign", "--allow-empty", "-m", "unsigned")
			require.NoError(t, os.RemoveAll(filepath.Join(dir, shared.SigningDir)))
		}, wantErr: octogit.ErrUnsignedCommit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeCompose(t, dir, "name: demo\n")
			pubLine := testutil.DeploymentRepo(t, dir)
			tt.tamper(t, dir, pubLine)

			signed, err := shared.SignedDeployment(t.Context(), dir)
			require.NoError(t, err)
			require.True(t, signed)

			_, err = shared.VerifyDeploymentHead(t.Context(), dir)
			if tt.wantErr == nil || tt.headPasses {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tt.wantErr)
				require.ErrorContains(t, err, testutil.RunGit(t, dir, "rev-parse", "HEAD"))
			}

			err = shared.VerifyDeployment(t.Context(), dir)
			if tt.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestSignedDeploymentIgnoresPlainProjects(t *testing.T) {
	testutil.GitIdentity(t)

	requirePlain := func(t *testing.T, dir string) {
		t.Helper()
		signed, err := shared.SignedDeployment(t.Context(), dir)
		require.NoError(t, err)
		require.False(t, signed)
		signed, err = shared.VerifyDeploymentHead(t.Context(), dir)
		require.NoError(t, err)
		require.False(t, signed)
	}

	t.Run("no repository", func(t *testing.T) {
		requirePlain(t, t.TempDir())
	})

	t.Run("repository without commits", func(t *testing.T) {
		dir := t.TempDir()
		testutil.RunGit(t, dir, "init", "-b", "main")
		requirePlain(t, dir)
	})

	t.Run("unsigned history and its shallow clone", func(t *testing.T) {
		dir := t.TempDir()
		testutil.RunGit(t, dir, "init", "-b", "main")
		writeCompose(t, dir, "name: plain\n")
		testutil.RunGit(t, dir, "add", "-A")
		testutil.RunGit(t, dir, "commit", "-m", "one")
		testutil.RunGit(t, dir, "commit", "--allow-empty", "-m", "two")
		requirePlain(t, dir)

		clone := filepath.Join(t.TempDir(), "clone")
		testutil.RunGit(t, dir, "clone", "--depth", "1", "file://"+dir, clone)
		requirePlain(t, clone)
	})

	t.Run("subfolder of a signed repository", func(t *testing.T) {
		dir := t.TempDir()
		testutil.DeploymentRepo(t, dir)
		sub := filepath.Join(dir, "sub")
		require.NoError(t, os.Mkdir(sub, 0o750))
		requirePlain(t, sub)
	})

	t.Run("canceled", func(t *testing.T) {
		dir := t.TempDir()
		testutil.RunGit(t, dir, "init", "-b", "main")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := shared.SignedDeployment(ctx, dir)
		require.ErrorIs(t, err, context.Canceled)
		_, err = shared.VerifyDeploymentHead(ctx, dir)
		require.ErrorIs(t, err, context.Canceled)
	})
}
