package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/testutil"
)

func fingerprintOf(t *testing.T, pubLine string) string {
	t.Helper()
	pubKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pubLine)) //nolint:dogsled // ssh.ParseAuthorizedKey returns 5 values
	require.NoError(t, err)
	return ssh.FingerprintSHA256(pubKey)
}

func TestOctoTrustListShowsDeploymentSigners(t *testing.T) {
	dir := t.TempDir()
	pubLine := testutil.DeploymentRepo(t, dir)

	out, err := runOctoCmd(t, dir, "", "trust", "list")
	require.NoError(t, err)
	require.Contains(t, out, "maintainer/")
	require.Contains(t, out, "signer/")
	require.Contains(t, out, fingerprintOf(t, pubLine))
	require.Contains(t, out, "active")
}

func TestOctoTrustAddLiteralKey(t *testing.T) {
	dir := t.TempDir()
	testutil.DeploymentRepo(t, dir)
	_, matePub := testutil.GenSSHKeyPair(t, t.TempDir(), "teammate")

	out, err := runOctoCmd(t, dir, "", "trust", "add", matePub)
	require.NoError(t, err)
	require.Contains(t, out, "added signer/")
	require.Contains(t, out, fingerprintOf(t, matePub))

	out, err = runOctoCmd(t, dir, "", "trust", "list")
	require.NoError(t, err)
	require.Contains(t, out, fingerprintOf(t, matePub))

	// The store edit is committed and the chain still verifies.
	ctx := context.Background()
	_, err = octogit.Verify(ctx, octogit.Config{Dir: dir}, "", "HEAD")
	require.NoError(t, err)
	log := testutil.RunGit(t, dir, "log", "--format=%s")
	require.Contains(t, log, "trust: add 1 signer key(s)")
}

func TestOctoTrustAddKeyFile(t *testing.T) {
	dir := t.TempDir()
	testutil.DeploymentRepo(t, dir)
	_, matePub := testutil.GenSSHKeyPair(t, t.TempDir(), "teammate")
	keyFile := filepath.Join(t.TempDir(), "teammate.pub")
	require.NoError(t, os.WriteFile(keyFile, []byte(matePub+"\n"), 0o600))

	out, err := runOctoCmd(t, dir, "", "trust", "add", "--role", "maintainer", keyFile)
	require.NoError(t, err)
	require.Contains(t, out, "added maintainer/")

	out, err = runOctoCmd(t, dir, "", "trust", "list")
	require.NoError(t, err)
	require.Contains(t, out, fingerprintOf(t, matePub))
}

func TestOctoTrustAddGitHubUser(t *testing.T) {
	dir := t.TempDir()
	testutil.DeploymentRepo(t, dir)
	_, matePub := testutil.GenSSHKeyPair(t, t.TempDir(), "teammate")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/alice/ssh_signing_keys" {
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "title": "laptop", "key": matePub}})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OCTOCOMPOSE_GITHUB_API", srv.URL)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("OCTOCOMPOSE_FORGE_TOKEN", "")

	out, err := runOctoCmd(t, dir, "", "trust", "add", "github:alice")
	require.NoError(t, err)
	require.Contains(t, out, fingerprintOf(t, matePub))
}

func TestOctoTrustAddRequiresMaintainer(t *testing.T) {
	dir := t.TempDir()
	testutil.DeploymentRepo(t, dir)

	// Add Bob as a plain signer, then switch the invoking identity to Bob.
	bobPriv, bobPub := testutil.GenSSHKeyPair(t, t.TempDir(), "bob")
	_, err := runOctoCmd(t, dir, "", "trust", "add", bobPub)
	require.NoError(t, err)

	cfgPath := filepath.Join(t.TempDir(), "gitconfig")
	content := "[user]\n\tname = Bob\n\temail = bob@example.com\n\tsigningKey = " + bobPriv + "\n[gpg]\n\tformat = ssh\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(content), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", cfgPath)

	// Bob is an active signer but not a maintainer: store edits are refused.
	_, carolPub := testutil.GenSSHKeyPair(t, t.TempDir(), "carol")
	_, err = runOctoCmd(t, dir, "", "trust", "add", carolPub)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not an active deployment maintainer")

	// The refused edit left no committed change.
	log := testutil.RunGit(t, dir, "log", "--format=%s")
	require.NotContains(t, log, "carol")
}

func TestOctoTrustRemoveRevokesSigner(t *testing.T) {
	dir := t.TempDir()
	testutil.DeploymentRepo(t, dir)
	_, matePub := testutil.GenSSHKeyPair(t, t.TempDir(), "teammate")
	_, err := runOctoCmd(t, dir, "", "trust", "add", matePub)
	require.NoError(t, err)

	out, err := runOctoCmd(t, dir, "", "trust", "remove", fingerprintOf(t, matePub))
	require.NoError(t, err)
	require.Contains(t, out, "revoked signer/")

	out, err = runOctoCmd(t, dir, "", "trust", "list")
	require.NoError(t, err)
	require.Contains(t, out, "revoked until")

	// The revocation is a valid maintainer-signed store edit.
	ctx := context.Background()
	_, err = octogit.Verify(ctx, octogit.Config{Dir: dir}, "", "HEAD")
	require.NoError(t, err)
}

func TestOctoTrustRemoveUnknownSigner(t *testing.T) {
	dir := t.TempDir()
	testutil.DeploymentRepo(t, dir)

	_, err := runOctoCmd(t, dir, "", "trust", "remove", "SHA256:doesnotexist")
	require.Error(t, err)
	require.Contains(t, err.Error(), "no deployment signer matches")
}

func TestOctoTrustCommandsRefuseNonRepository(t *testing.T) {
	dir := t.TempDir()
	_, err := runOctoCmd(t, dir, "", "trust", "list")
	require.Error(t, err)
	require.Contains(t, err.Error(), "not a git repository")
}
