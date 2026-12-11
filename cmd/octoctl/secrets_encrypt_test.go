package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/secrets"
)

func TestOctoSecretsEncryptMovesPlaintextToAge(t *testing.T) {
	cwd, id := editTestDeploy(t, "compose.yaml", editComposeYAML)

	plainPath := filepath.Join(cwd, "octocompose", "secrets", "db_password")
	require.NoError(t, os.MkdirAll(filepath.Dir(plainPath), 0o750))
	require.NoError(t, os.WriteFile(plainPath, []byte("plain-db-pass"), 0o600))

	out, errOut, err := runSecretsCLIStdin(t, cwd, strings.NewReader(""), "octo", "secrets", "encrypt", "db_password")
	require.NoError(t, err, "stderr: %s", errOut)
	require.Contains(t, out, "encrypted octocompose/secrets/db_password -> octocompose/secrets/db_password.age (scope: root, recipients: 1)")
	require.NotContains(t, out+errOut, "plain-db-pass")
	require.NoFileExists(t, plainPath)
	require.Equal(t, "plain-db-pass", decryptAgeFile(t, cwd, "octocompose/secrets/db_password.age", id))

	// Already encrypted now: refuse.
	_, _, err = runSecretsCLIStdin(t, cwd, strings.NewReader(""), "octo", "secrets", "encrypt", "db_password")
	require.Error(t, err)
	require.Contains(t, err.Error(), "already encrypted")
}

func TestOctoSecretsEncryptJSONAndDryRun(t *testing.T) {
	cwd, _ := editTestDeploy(t, "compose.yaml", editComposeYAML)
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "secrets", "db_password"), []byte("v"), 0o600))

	out, errOut, err := runSecretsCLIStdin(t, cwd, strings.NewReader(""), "octo", "secrets", "encrypt", "--dry-run", "--json", "db_password")
	require.NoError(t, err, "stderr: %s", errOut)
	var res secrets.EditResult
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	require.Equal(t, "octocompose/secrets/db_password.age", res.Path)
	require.True(t, res.DryRun)
	require.True(t, res.Created)
	require.True(t, res.Declared)
	require.FileExists(t, filepath.Join(cwd, "octocompose", "secrets", "db_password"), "dry-run keeps the plaintext")
	require.NoFileExists(t, filepath.Join(cwd, "octocompose", "secrets", "db_password.age"))
}

func TestOctoSecretsEncryptRefusals(t *testing.T) {
	cwd, id := editTestDeploy(t, "compose.yaml", `
name: enc
services:
  app:
    image: nginx:1.27
    secrets: [shell_tok, ext, bare, amb, missing]
secrets:
  shell_tok:
    environment: SHELL_TOK
  ext:
    external: true
  bare: {}
  amb:
    file: ./octocompose/secrets/amb
  missing:
    file: ./octocompose/secrets/missing
`)
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets"), 0o750))
	writeAgeSecret(t, cwd, "octocompose/secrets/amb.age", "x", id)
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "secrets", "amb"), []byte("x"), 0o600))

	for _, tc := range []struct{ name, want string }{
		{"shell_tok", "unmanaged environment"},
		{"ext", "external"},
		{"bare", "neither file: nor environment"},
		{"amb", "both plaintext and encrypted"},
		{"nope", "not declared"},
	} {
		_, _, err := runSecretsCLIStdin(t, cwd, strings.NewReader(""), "octo", "secrets", "encrypt", tc.name)
		require.Error(t, err, tc.name)
		require.Contains(t, err.Error(), tc.want, tc.name)
	}

	// Declared but no file at the addressed path.
	_, _, err := runSecretsCLIStdin(t, cwd, strings.NewReader(""), "octo", "secrets", "encrypt", "missing")
	require.Error(t, err)
	require.Contains(t, err.Error(), "nothing to encrypt")
}

func TestOctoSecretsEncryptStrictTarget(t *testing.T) {
	cwd, id := editTestDeploy(t, "compose.yaml", editComposeYAML)
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "secrets", "db_password"), []byte("global-plain"), 0o600))

	// -t with no target plaintext: nothing to encrypt there; global untouched.
	_, _, err := runSecretsCLIStdin(t, cwd, strings.NewReader(""), "-t", "dev@incus", "octo", "secrets", "encrypt", "db_password")
	require.Error(t, err)
	require.Contains(t, err.Error(), "nothing to encrypt")
	require.Contains(t, err.Error(), "octocompose/targets/dev@incus/secrets/db_password")
	require.FileExists(t, filepath.Join(cwd, "octocompose", "secrets", "db_password"))

	// Target plaintext gets migrated; global stays.
	targetPlain := filepath.Join(cwd, "octocompose", "targets", "dev@incus", "secrets", "db_password")
	require.NoError(t, os.MkdirAll(filepath.Dir(targetPlain), 0o750))
	require.NoError(t, os.WriteFile(targetPlain, []byte("dev-plain"), 0o600))

	out, errOut, err := runSecretsCLIStdin(t, cwd, strings.NewReader(""), "-t", "dev@incus", "octo", "secrets", "encrypt", "db_password")
	require.NoError(t, err, "stderr: %s", errOut)
	require.Contains(t, out, "encrypted octocompose/targets/dev@incus/secrets/db_password -> octocompose/targets/dev@incus/secrets/db_password.age (scope: dev@incus")
	require.NoFileExists(t, targetPlain)
	require.Equal(t, "dev-plain", decryptAgeFile(t, cwd, "octocompose/targets/dev@incus/secrets/db_password.age", id))
	require.FileExists(t, filepath.Join(cwd, "octocompose", "secrets", "db_password"), "global plaintext untouched")
}
