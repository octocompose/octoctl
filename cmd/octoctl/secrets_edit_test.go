package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/octocompose/octoctl/internal/testutil"

	"filippo.io/age"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/secrets"
)

func runSecretsCLIStdin(t *testing.T, cwd string, in io.Reader, args ...string) (string, string, error) {
	t.Helper()

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(cwd, args)
	eng.GlobalConfigPath = ""
	eng.In = in
	eng.Out = &out
	eng.Err = &errBuf
	err := run(context.Background(), eng)
	return out.String(), errBuf.String(), err
}

// editTestDeploy builds a deployment with one repo recipient and a host-local
// identity, and resolves the default@incus target via OCTOCOMPOSE_OPERATOR.
func editTestDeploy(t *testing.T, composeName string, composeContent string) (string, *age.HybridIdentity) {
	t.Helper()
	cfgHome := isolateCLIAgeEnv(t)
	t.Setenv("OCTOCOMPOSE_OPERATOR", "incus")

	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	idDir := filepath.Join(cfgHome, "octocompose", "identities")
	require.NoError(t, os.MkdirAll(idDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(idDir, "default.key"), []byte(id.String()+"\n"), 0o600))

	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, composeName), []byte(composeContent), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "recipients", "ops"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "recipients", "ops", "key.pub"),
		[]byte(id.Recipient().String()+"\n"), 0o644))
	testutil.DeploymentRepo(t, cwd)

	return cwd, id
}

const editComposeYAML = `
name: editapp
services:
  app:
    image: nginx:1.27
    secrets: [db_password]
secrets:
  db_password:
    file: ./octocompose/secrets/db_password
`

func writeAgeSecret(t *testing.T, cwd string, rel string, value string, id *age.HybridIdentity) {
	t.Helper()
	path := filepath.Join(cwd, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, secrets.WriteEncryptedSecret(path, []byte(value), []age.Recipient{id.Recipient()}))
}

func decryptAgeFile(t *testing.T, cwd string, rel string, id *age.HybridIdentity) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cwd, filepath.FromSlash(rel)))
	require.NoError(t, err)
	plain, err := secrets.Decrypt(data, []age.Identity{id})
	require.NoError(t, err)
	return string(plain)
}

func TestOctoSecretsEditPipeOverwrite(t *testing.T) {
	cwd, id := editTestDeploy(t, "compose.yaml", editComposeYAML)
	writeAgeSecret(t, cwd, "octocompose/secrets/db_password.age", "old-value", id)

	for i, tc := range []struct {
		stdin string
		want  string
	}{
		{"hunter2\n", "hunter2"},
		{"hunter2", "hunter2"},
		{"hunter2\n\n", "hunter2\n"},
		{"hunter2\r\n", "hunter2"},
	} {
		out, errOut, err := runSecretsCLIStdin(t, cwd, strings.NewReader(tc.stdin), "octo", "secrets", "edit", "db_password")
		require.NoError(t, err, "case %d stderr: %s", i, errOut)
		require.Contains(t, out, "wrote octocompose/secrets/db_password.age (scope: root, recipients: 1)")
		require.NotContains(t, out+errOut, "hunter2")
		require.Equal(t, tc.want, decryptAgeFile(t, cwd, "octocompose/secrets/db_password.age", id), "case %d", i)
	}

	for _, stdin := range []string{"", "\n", "\r\n"} {
		_, _, err := runSecretsCLIStdin(t, cwd, strings.NewReader(stdin), "octo", "secrets", "edit", "db_password")
		require.ErrorIs(t, err, secrets.ErrEmptySecret, "stdin %q", stdin)
		require.Contains(t, err.Error(), "printf %s")
	}
	require.Equal(t, "hunter2", decryptAgeFile(t, cwd, "octocompose/secrets/db_password.age", id), "failed pipes must not write")
}

func TestOctoSecretsEditDevNullNeverOpensEditor(t *testing.T) {
	cwd, id := editTestDeploy(t, "compose.yaml", editComposeYAML)
	writeAgeSecret(t, cwd, "octocompose/secrets/db_password.age", "old-value", id)

	sentinel := filepath.Join(t.TempDir(), "sentinel")
	script := filepath.Join(t.TempDir(), "editor.sh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ntouch \""+sentinel+"\"\n"), 0o755))
	t.Setenv("EDITOR", script)
	t.Setenv("VISUAL", "")

	devNull, err := os.Open(os.DevNull)
	require.NoError(t, err)
	defer func() { _ = devNull.Close() }()

	_, _, err = runSecretsCLIStdin(t, cwd, devNull, "octo", "secrets", "edit", "db_password")
	require.ErrorIs(t, err, secrets.ErrEmptySecret)
	require.NoFileExists(t, sentinel, "/dev/null stdin must error, never open an editor")
}

func mustID(t *testing.T) *age.HybridIdentity {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	return id
}

func TestOctoSecretsEditEditorMode(t *testing.T) {
	cfgHome := isolateCLIAgeEnv(t)
	id := mustID(t)
	idDir := filepath.Join(cfgHome, "octocompose", "identities")
	require.NoError(t, os.MkdirAll(idDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(idDir, "default.key"), []byte(id.String()+"\n"), 0o600))

	cwd := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "recipients"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "recipients", "k.pub"), []byte(id.Recipient().String()+"\n"), 0o644))
	writeAgeSecret(t, cwd, "octocompose/secrets/db_password.age", "original-secret", id)

	resolved, err := secrets.Resolve(cwd, "", "octocompose/secrets/db_password")
	require.NoError(t, err)

	writeScript := func(t *testing.T, body string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "editor.sh")
		require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755))
		return p
	}

	baseArgs := func(editor string) editArgs {
		return editArgs{
			cwd:              cwd,
			name:             "db_password",
			relPath:          "octocompose/secrets/db_password.age",
			declared:         true,
			existing:         &resolved,
			editor:           editor,
			configRecipients: nil,
			identityOptions:  secrets.DefaultIdentityOptions(nil),
		}
	}

	t.Run("script overwrites", func(t *testing.T) {
		editor := writeScript(t, `printf 'brand-new' > "$1"`)
		var out, errBuf bytes.Buffer
		err := editSecret(context.Background(), strings.NewReader(""), &out, &errBuf, editModeEditor, baseArgs(editor))
		require.NoError(t, err)
		require.Contains(t, out.String(), "wrote octocompose/secrets/db_password.age")
		require.Equal(t, "brand-new", decryptAgeFile(t, cwd, "octocompose/secrets/db_password.age", id))
	})

	t.Run("untouched save is unchanged", func(t *testing.T) {
		before, err := os.ReadFile(filepath.Join(cwd, "octocompose", "secrets", "db_password.age"))
		require.NoError(t, err)
		editor := writeScript(t, "exit 0")
		var out, errBuf bytes.Buffer
		err = editSecret(context.Background(), strings.NewReader(""), &out, &errBuf, editModeEditor, baseArgs(editor))
		require.NoError(t, err)
		require.Contains(t, out.String(), "unchanged octocompose/secrets/db_password.age")
		after, err := os.ReadFile(filepath.Join(cwd, "octocompose", "secrets", "db_password.age"))
		require.NoError(t, err)
		require.Equal(t, before, after, "unchanged must not write")
	})

	t.Run("exit 1 errors and leaves file untouched", func(t *testing.T) {
		before, err := os.ReadFile(filepath.Join(cwd, "octocompose", "secrets", "db_password.age"))
		require.NoError(t, err)
		editor := writeScript(t, "exit 1")
		var out, errBuf bytes.Buffer
		err = editSecret(context.Background(), strings.NewReader(""), &out, &errBuf, editModeEditor, baseArgs(editor))
		require.Error(t, err)
		after, err := os.ReadFile(filepath.Join(cwd, "octocompose", "secrets", "db_password.age"))
		require.NoError(t, err)
		require.Equal(t, before, after)
	})

	t.Run("corrupt prefill warns then repairs", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "secrets", "db_password.age"), []byte("not-age"), 0o600))
		editor := writeScript(t, `printf 'repaired' > "$1"`)
		var out, errBuf bytes.Buffer
		err := editSecret(context.Background(), strings.NewReader(""), &out, &errBuf, editModeEditor, baseArgs(editor))
		require.NoError(t, err)
		require.Contains(t, errBuf.String(), "warning: cannot read current value")
		require.Contains(t, out.String(), "wrote octocompose/secrets/db_password.age")
		require.Equal(t, "repaired", decryptAgeFile(t, cwd, "octocompose/secrets/db_password.age", id))
		writeAgeSecret(t, cwd, "octocompose/secrets/db_password.age", "original-secret", id)
	})

	t.Run("no editor configured names all three", func(t *testing.T) {
		t.Setenv("VISUAL", "")
		t.Setenv("EDITOR", "")
		var out, errBuf bytes.Buffer
		err := editSecret(context.Background(), strings.NewReader(""), &out, &errBuf, editModeEditor, baseArgs(""))
		require.Error(t, err)
		require.Contains(t, err.Error(), "--editor")
		require.Contains(t, err.Error(), "VISUAL")
		require.Contains(t, err.Error(), "EDITOR")
	})
}

func TestOctoSecretsEditEditorFlagInPipeModeErrors(t *testing.T) {
	cwd, id := editTestDeploy(t, "compose.yaml", editComposeYAML)
	writeAgeSecret(t, cwd, "octocompose/secrets/db_password.age", "old", id)

	_, _, err := runSecretsCLIStdin(t, cwd, strings.NewReader("x\n"), "octo", "secrets", "edit", "db_password", "--editor", "vim")
	require.Error(t, err)
	require.Contains(t, err.Error(), "--editor requires a terminal")
}

func TestOctoSecretsEditCUEDeployment(t *testing.T) {
	cwd, id := editTestDeploy(t, "compose.cue", `package app
name: "cueapp"
services: app: {
	image: "nginx:1.27"
	secrets: ["api_key"]
}
secrets: api_key: file: "./octocompose/secrets/api_key"
`)

	out, errOut, err := runSecretsCLIStdin(t, cwd, strings.NewReader("cue-secret\n"), "octo", "secrets", "edit", "api_key", "--create")
	require.NoError(t, err, "stderr: %s", errOut)
	require.Contains(t, out, "created octocompose/secrets/api_key.age")
	require.Equal(t, "cue-secret", decryptAgeFile(t, cwd, "octocompose/secrets/api_key.age", id))
}

func TestOctoSecretsEditFilePathAndEnvSecrets(t *testing.T) {
	cwd, id := editTestDeploy(t, "compose.yaml", `
name: addr
services:
  app:
    image: nginx:1.27
    secrets: [tls, db_env]
secrets:
  tls:
    file: ./certs/tls.pem
  db_env:
    environment: DB_ENV
    x-octocompose: {}
`)
	writeAgeSecret(t, cwd, "certs/tls.pem.age", "old-cert", id)
	writeAgeSecret(t, cwd, "octocompose/secrets/db_env.age", "old-env", id)

	out, errOut, err := runSecretsCLIStdin(t, cwd, strings.NewReader("new-cert\n"), "octo", "secrets", "edit", "tls")
	require.NoError(t, err, "stderr: %s", errOut)
	require.Contains(t, out, "wrote certs/tls.pem.age")
	require.Equal(t, "new-cert", decryptAgeFile(t, cwd, "certs/tls.pem.age", id))

	out, errOut, err = runSecretsCLIStdin(t, cwd, strings.NewReader("new-env\n"), "octo", "secrets", "edit", "db_env")
	require.NoError(t, err, "stderr: %s", errOut)
	require.Contains(t, out, "wrote octocompose/secrets/db_env.age")
	require.Equal(t, "new-env", decryptAgeFile(t, cwd, "octocompose/secrets/db_env.age", id))
}

func TestOctoSecretsEditAddressingRefusalsAndCreate(t *testing.T) {
	cwd, id := editTestDeploy(t, "compose.yaml", `
name: refuse
services:
  app:
    image: nginx:1.27
    secrets: [shell_tok, ext, bare, plain]
secrets:
  shell_tok:
    environment: SHELL_TOK
  ext:
    external: true
  bare: {}
  plain:
    file: ./octocompose/secrets/plain
`)
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "secrets", "plain"), []byte("plaintext-value"), 0o600))

	cases := []struct {
		name   string
		create bool
		want   string
	}{
		{"shell_tok", true, "unmanaged environment"},
		{"shell_tok", false, "unmanaged environment"},
		{"ext", false, "external"},
		{"bare", false, "neither file: nor environment"},
		{"plain", false, ".age only"},
	}
	for _, tc := range cases {
		args := []string{"octo", "secrets", "edit", tc.name}
		if tc.create {
			args = append(args, "--create")
		}
		_, _, err := runSecretsCLIStdin(t, cwd, strings.NewReader("x\n"), args...)
		require.Error(t, err, tc.name)
		require.Contains(t, err.Error(), tc.want, tc.name)
	}

	// Undeclared name lists declarations; --create writes by convention.
	_, _, err := runSecretsCLIStdin(t, cwd, strings.NewReader("x\n"), "octo", "secrets", "edit", "nope")
	require.Error(t, err)
	require.Contains(t, err.Error(), "not declared")
	require.Contains(t, err.Error(), "shell_tok")

	out, errOut, err := runSecretsCLIStdin(t, cwd, strings.NewReader("extra-val\n"), "octo", "secrets", "edit", "--create", "extra")
	require.NoError(t, err, "stderr: %s", errOut)
	require.Contains(t, out, "created octocompose/secrets/extra.age")
	require.Equal(t, "extra-val", decryptAgeFile(t, cwd, "octocompose/secrets/extra.age", id))

	_, _, err = runSecretsCLIStdin(t, cwd, strings.NewReader("again\n"), "octo", "secrets", "edit", "--create", "extra")
	require.ErrorIs(t, err, secrets.ErrSecretExists)

	_, _, err = runSecretsCLIStdin(t, cwd, strings.NewReader("x\n"), "octo", "secrets", "edit", "--create", "a/b")
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid secret name")
}

func TestOctoSecretsEditStrictTargetScoping(t *testing.T) {
	cwd, id := editTestDeploy(t, "compose.yaml", editComposeYAML)
	writeAgeSecret(t, cwd, "octocompose/secrets/db_password.age", "global-val", id)
	globalBefore, err := os.ReadFile(filepath.Join(cwd, "octocompose", "secrets", "db_password.age"))
	require.NoError(t, err)

	// Explicit -t with no target file: ErrNotFound naming the target path, global untouched.
	_, _, err = runSecretsCLIStdin(t, cwd, strings.NewReader("x\n"), "-t", "dev@incus", "octo", "secrets", "edit", "db_password")
	require.ErrorIs(t, err, secrets.ErrNotFound)
	require.Contains(t, err.Error(), "octocompose/targets/dev@incus/secrets/db_password")

	// --create -t writes the target file even though a global exists.
	out, errOut, err := runSecretsCLIStdin(t, cwd, strings.NewReader("dev-val\n"), "-t", "dev@incus", "octo", "secrets", "edit", "--create", "db_password")
	require.NoError(t, err, "stderr: %s", errOut)
	require.Contains(t, out, "created octocompose/targets/dev@incus/secrets/db_password.age (scope: dev@incus")
	require.Equal(t, "dev-val", decryptAgeFile(t, cwd, "octocompose/targets/dev@incus/secrets/db_password.age", id))

	// Repeating --create -t refuses.
	_, _, err = runSecretsCLIStdin(t, cwd, strings.NewReader("x\n"), "-t", "dev@incus", "octo", "secrets", "edit", "--create", "db_password")
	require.ErrorIs(t, err, secrets.ErrSecretExists)

	// Editing with -t touches only the target file.
	out, errOut, err = runSecretsCLIStdin(t, cwd, strings.NewReader("dev-val-2\n"), "-t", "dev@incus", "octo", "secrets", "edit", "db_password")
	require.NoError(t, err, "stderr: %s", errOut)
	require.Contains(t, out, "wrote octocompose/targets/dev@incus/secrets/db_password.age")
	require.Equal(t, "dev-val-2", decryptAgeFile(t, cwd, "octocompose/targets/dev@incus/secrets/db_password.age", id))
	globalAfter, err := os.ReadFile(filepath.Join(cwd, "octocompose", "secrets", "db_password.age"))
	require.NoError(t, err)
	require.Equal(t, globalBefore, globalAfter, "target-scoped edit must not touch the global file")
}

func TestOctoSecretsEditJSONAndDryRun(t *testing.T) {
	cwd, id := editTestDeploy(t, "compose.yaml", editComposeYAML)

	out, errOut, err := runSecretsCLIStdin(t, cwd, strings.NewReader("json-val\n"), "octo", "secrets", "edit", "--create", "--json", "db_password")
	require.NoError(t, err, "stderr: %s", errOut)
	var res secrets.EditResult
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	require.Equal(t, "octocompose/secrets/db_password.age", res.Path)
	require.Equal(t, "root", res.Scope)
	require.True(t, res.Created)
	require.True(t, res.Declared)
	require.False(t, res.Unchanged)
	require.False(t, res.DryRun)
	require.Equal(t, "json-val", decryptAgeFile(t, cwd, "octocompose/secrets/db_password.age", id))

	// Dry-run leaves the tree untouched but still emits JSON.
	before, err := os.ReadFile(filepath.Join(cwd, "octocompose", "secrets", "db_password.age"))
	require.NoError(t, err)
	out, errOut, err = runSecretsCLIStdin(t, cwd, strings.NewReader("dry-val\n"), "octo", "secrets", "edit", "--dry-run", "--json", "db_password")
	require.NoError(t, err, "stderr: %s", errOut)
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	require.True(t, res.DryRun)
	require.False(t, res.Created)
	after, err := os.ReadFile(filepath.Join(cwd, "octocompose", "secrets", "db_password.age"))
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Equal(t, "json-val", decryptAgeFile(t, cwd, "octocompose/secrets/db_password.age", id))
}

func TestOctoSecretsEditCreateToleratesBrokenRender(t *testing.T) {
	cwd, id := editTestDeploy(t, "compose.yaml", `
name: broken
x-octocompose:
  charts:
    - chart: ./does/not/exist
services:
  app:
    image: nginx:1.27
`)

	out, errOut, err := runSecretsCLIStdin(t, cwd, strings.NewReader("fallback-val\n"), "octo", "secrets", "edit", "--create", "extra")
	require.NoError(t, err)
	require.Contains(t, errOut, "warning: render failed")
	require.Contains(t, out, "created octocompose/secrets/extra.age")
	require.Equal(t, "fallback-val", decryptAgeFile(t, cwd, "octocompose/secrets/extra.age", id))

	// Without --create the render error surfaces.
	_, _, err = runSecretsCLIStdin(t, cwd, strings.NewReader("x\n"), "octo", "secrets", "edit", "extra")
	require.Error(t, err)
}
