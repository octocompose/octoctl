package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/octocompose/octoctl/internal/testutil"

	"filippo.io/age"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/secrets"
)

func isolateCLIAgeEnv(t *testing.T) string {
	t.Helper()

	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")
	return cfgHome
}

func runSecretsCLI(t *testing.T, cwd string, globalCfg string, args ...string) (string, string, error) {
	t.Helper()

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(cwd, args)
	eng.GlobalConfigPath = globalCfg
	eng.Out = &out
	eng.Err = &errBuf
	err := run(context.Background(), eng)
	return out.String(), errBuf.String(), err
}

func TestOctoSecretsRekeyFullLifecycleInitRotateRender(t *testing.T) {
	testutil.GitIdentity(t)
	cfgHome := isolateCLIAgeEnv(t)

	idA, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	idB, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	// Host-local config initially holds key A.
	idADir := filepath.Join(cfgHome, "octocompose", "identities")
	recADir := filepath.Join(cfgHome, "octocompose", "recipients")
	require.NoError(t, os.MkdirAll(idADir, 0o700))
	require.NoError(t, os.MkdirAll(recADir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(idADir, "default.key"), []byte(idA.String()+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(recADir, "default.pub"), []byte(idA.Recipient().String()+"\n"), 0o644))

	// Create a local chart with a generated secret and a prompted secret.
	workDir := t.TempDir()
	chartDir := filepath.Join(workDir, "charts", "app", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(chartDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"), []byte(`package app
meta: {
	name: "app"
	appVersion: "1.0.0"
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "config.cue"), []byte("package app\nvalues: {}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "services.cue"), []byte(`package app
secrets: {
	app_key: {
		file: *"./octocompose/secrets/app_key" | string
		"x-octocompose": generate: "urlsafe:32"
	}
	smtp_pass: {
		file: *"./octocompose/secrets/smtp_pass" | string
		"x-octocompose": prompt: "SMTP password"
	}
}
services: web: {
	image: *"docker.io/library/nginx:1.27" | string
	secrets: ["app_key", "smtp_pass"]
}
`), 0o600))

	deployDir := filepath.Join(workDir, "deploy")
	const smtpSecret = "super-secret-smtp-value-99"
	answers := strings.Join([]string{"yaml", "app-stack", "podman", "local", smtpSecret}, "\n") + "\n"

	var initOut bytes.Buffer
	initEng := octo.NewEngine(workDir, []string{"octo", "init", "./charts/app/v1.0.0/r1", deployDir})
	initEng.GlobalConfigPath = ""
	initEng.In = strings.NewReader(answers)
	initEng.Out = &initOut
	initEng.Err = &bytes.Buffer{}
	require.NoError(t, run(context.Background(), initEng))

	// Capture original decrypted app_key using key A.
	appKeyRes, err := secrets.Resolve(deployDir, "default@podman", "./octocompose/secrets/app_key")
	require.NoError(t, err)
	origAppKey, err := secrets.ReadSecret(appKeyRes, []age.Identity{idA})
	require.NoError(t, err)
	require.Len(t, string(origAppKey), 32)

	// Rotate: move old key A to a backup file, install new key B in identities/ and repo recipients/.
	oldKeyBackup := filepath.Join(t.TempDir(), "old-a.key")
	require.NoError(t, os.WriteFile(oldKeyBackup, []byte(idA.String()+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(idADir, "default.key"), []byte(idB.String()+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(recADir, "default.pub"), []byte(idB.Recipient().String()+"\n"), 0o644))

	// Replace pinned repo recipient (if init pinned key A) with key B.
	repoRecDir := filepath.Join(deployDir, "octocompose", "recipients")
	require.NoError(t, os.RemoveAll(repoRecDir))
	require.NoError(t, os.MkdirAll(filepath.Join(repoRecDir, "ops"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(repoRecDir, "ops", "keyB.pub"), []byte(idB.Recipient().String()+"\n"), 0o644))

	origAppKeyCipher, err := os.ReadFile(filepath.Join(deployDir, "octocompose", "secrets", "app_key.age"))
	require.NoError(t, err)

	// 1. Dry-run with --identity <oldKeyBackup> validates without touching files.
	out, errOut, err := runSecretsCLI(t, deployDir, "", "octo", "secrets", "rekey", "--dry-run", "--verify", "--identity", oldKeyBackup)
	require.NoError(t, err, "stderr: %s", errOut)
	require.Contains(t, out, "dry-run octocompose/secrets/app_key.age (scope: root, recipients: 1)")
	require.Contains(t, out, "dry-run octocompose/secrets/smtp_pass.age (scope: root, recipients: 1)")
	require.NotContains(t, out+errOut, smtpSecret)
	require.NotContains(t, out+errOut, string(origAppKey))

	afterDryCipher, err := os.ReadFile(filepath.Join(deployDir, "octocompose", "secrets", "app_key.age"))
	require.NoError(t, err)
	require.Equal(t, origAppKeyCipher, afterDryCipher)

	// 2. Real rekey with --verify --identity <oldKeyBackup> re-encrypts to key B.
	out, errOut, err = runSecretsCLI(t, deployDir, "", "octo", "secrets", "rekey", "--verify", "--identity", oldKeyBackup)
	require.NoError(t, err, "stderr: %s", errOut)
	require.Contains(t, out, "rekeyed octocompose/secrets/app_key.age (scope: root, recipients: 1)")
	require.Contains(t, out, "rekeyed octocompose/secrets/smtp_pass.age (scope: root, recipients: 1)")
	require.NotContains(t, out+errOut, smtpSecret)
	require.NotContains(t, out+errOut, string(origAppKey))

	// 3. Render with new key B succeeds and materializes exact original values.
	rendered, err := render.Build(context.Background(), render.Options{
		Cwd:             deployDir,
		Target:          "default@podman",
		IdentityOptions: &secrets.IdentityOptions{InlineKey: idB.String()},
	})
	require.NoError(t, err)
	gotSMTP, err := os.ReadFile(filepath.Join(deployDir, "builds", "default@podman", rendered.Project, "secrets", "smtp_pass"))
	require.NoError(t, err)
	require.Equal(t, smtpSecret, string(gotSMTP))
	gotAppKey, err := os.ReadFile(filepath.Join(deployDir, "builds", "default@podman", rendered.Project, "secrets", "app_key"))
	require.NoError(t, err)
	require.Equal(t, string(origAppKey), string(gotAppKey))

	// 4. Render with old key A fails.
	_, err = render.Build(context.Background(), render.Options{
		Cwd:             deployDir,
		Target:          "default@podman",
		IdentityOptions: &secrets.IdentityOptions{InlineKey: idA.String()},
	})
	require.Error(t, err)
}

func TestOctoSecretsRekeyTargetsAmbientEnvJSONAndAlias(t *testing.T) {
	isolateCLIAgeEnv(t)
	// Empty PATH proves target resolution is 100% engine-free / offline.
	t.Setenv("PATH", t.TempDir())

	idA, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	idB, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	devID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd := t.TempDir()
	rootSec := filepath.Join(cwd, "octocompose", "secrets", "root.age")
	devSec := filepath.Join(cwd, "octocompose", "targets", "dev@incus", "secrets", "db.age")
	prodSec := filepath.Join(cwd, "octocompose", "targets", "prod@incus", "secrets", "db.age")

	const rootVal = "root-secret-never-print"
	const devVal = "dev-secret-never-print"
	const prodVal = "prod-secret-never-print"

	require.NoError(t, secrets.WriteEncryptedSecret(rootSec, []byte(rootVal), []age.Recipient{idA.Recipient()}))
	require.NoError(t, secrets.WriteEncryptedSecret(devSec, []byte(devVal), []age.Recipient{idA.Recipient()}))
	require.NoError(t, secrets.WriteEncryptedSecret(prodSec, []byte(prodVal), []age.Recipient{idA.Recipient()}))

	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "recipients", "ops"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "recipients", "ops", "keyB.pub"), []byte(idB.Recipient().String()+"\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "targets", "dev@incus", "recipients", "dev"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "targets", "dev@incus", "recipients", "dev", "dev.pub"), []byte(devID.Recipient().String()+"\n"), 0o644))

	// Configure old identity via compose.yaml x-octocompose.octoctl.age.identities.
	oldKeyFile := filepath.Join(t.TempDir(), "old.key")
	require.NoError(t, os.WriteFile(oldKeyFile, []byte(idA.String()+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte(`
name: multi
x-octocompose:
  octoctl:
    age:
      identities:
        - `+oldKeyFile+`
services:
  web:
    image: nginx:1.27
`), 0o600))

	testutil.DeploymentRepo(t, cwd)

	// 1. Engine-free -t dev resolves to dev@incus and emits valid JSON without leaking plaintext.
	out, errOut, err := runSecretsCLI(t, cwd, "", "-t", "dev", "octo", "secrets", "rekey", "--json")
	require.NoError(t, err, "stderr: %s", errOut)
	require.NotContains(t, out+errOut, devVal)
	require.NotContains(t, out+errOut, rootVal)

	var jsonRes secrets.RekeyResult
	require.NoError(t, json.Unmarshal([]byte(out), &jsonRes))
	require.False(t, jsonRes.DryRun)
	require.Len(t, jsonRes.Files, 1)
	require.Equal(t, secrets.RekeyEntry{
		Path:           "octocompose/targets/dev@incus/secrets/db.age",
		Scope:          "dev@incus",
		RecipientCount: 2,
	}, jsonRes.Files[0])

	// 2. Typo target fails cleanly with ErrTargetNotFound instead of silently succeeding.
	_, _, err = runSecretsCLI(t, cwd, "", "octo", "secrets", "rekey", "-t", "prodx")
	require.ErrorIs(t, err, octo.ErrTargetNotFound)

	// 3. Ambient OCTOCOMPOSE_TARGET does NOT conflict with --root-only or positional paths.
	t.Setenv("OCTOCOMPOSE_TARGET", "dev@incus")
	out, errOut, err = runSecretsCLI(t, cwd, "", "octo", "secrets", "rekey", "--root-only")
	require.NoError(t, err, "stderr: %s", errOut)
	require.Contains(t, out, "rekeyed octocompose/secrets/root.age (scope: root, recipients: 1)")
	require.NotContains(t, out, "prod@incus")

	// Explicit positional path overrides ambient OCTOCOMPOSE_TARGET.
	out, errOut, err = runSecretsCLI(t, cwd, "", "octo", "secrets", "rekey", "octocompose/targets/prod@incus/secrets/db.age")
	require.NoError(t, err, "stderr: %s", errOut)
	require.Contains(t, out, "rekeyed octocompose/targets/prod@incus/secrets/db.age (scope: prod@incus, recipients: 1)")
	require.NotContains(t, out+errOut, prodVal)

	// Explicit -t combined with --root-only is rejected.
	_, _, err = runSecretsCLI(t, cwd, "", "octo", "secrets", "rekey", "-t", "dev@incus", "--root-only")
	require.Error(t, err)

	// 4. Ambiguous target (-t dev when dev@podman also exists) returns ErrAmbiguousTarget.
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "targets", "dev@podman"), 0o750))
	_, _, err = runSecretsCLI(t, cwd, "", "octo", "secrets", "rekey", "-t", "dev")
	require.ErrorIs(t, err, octo.ErrAmbiguousTarget)
}

func TestOctoSecretsGenerateIdentity(t *testing.T) {
	cfgHome := isolateCLIAgeEnv(t)
	cwd := t.TempDir()

	runCmd := func(cwd string, stdin string, args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, args)
		eng.GlobalConfigPath = ""
		eng.In = strings.NewReader(stdin)
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), err
	}

	// An explicit identity generates without prompting.
	out, err := runCmd(cwd, "", "octo", "secrets", "generate-identity", "work")
	require.NoError(t, err)
	require.NotContains(t, out, "Identity [")

	idPath := filepath.Join(cfgHome, "octocompose", "identities", "work.key")
	recPath := filepath.Join(cfgHome, "octocompose", "recipients", "work.pub")
	require.Contains(t, out, "created age identity in "+idPath+" (mode 0600, keep private)")
	require.Contains(t, out, "saved public recipient in "+recPath)
	require.NotContains(t, out, "pinned recipient")

	idInfo, err := os.Stat(idPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), idInfo.Mode().Perm())
	recInfo, err := os.Stat(recPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o644), recInfo.Mode().Perm())

	// The generated recipient and identity load through the default host-local options.
	recBytes, err := os.ReadFile(recPath)
	require.NoError(t, err)
	recOpts := secrets.DefaultRecipientOptions(cwd, "default@incus", nil)
	loadedRecs, err := secrets.LoadRecipients(recOpts)
	require.NoError(t, err)
	require.Len(t, loadedRecs, 1)
	require.Equal(t, strings.TrimSpace(string(recBytes)), loadedRecs[0].Raw)

	loadedIDs, err := secrets.LoadIdentities(secrets.IdentityOptions{DefaultDir: filepath.Join(cfgHome, "octocompose", "identities")})
	require.NoError(t, err)
	require.NotEmpty(t, loadedIDs)

	// Without an identity it prompts, and an empty answer takes the default.
	promptOut, err := runCmd(cwd, "laptop\n", "octo", "secrets", "generate-identity")
	require.NoError(t, err)
	require.Contains(t, promptOut, "Identity [default]: ")
	require.Contains(t, promptOut, "created age identity in "+filepath.Join(cfgHome, "octocompose", "identities", "laptop.key"))
	require.FileExists(t, filepath.Join(cfgHome, "octocompose", "recipients", "laptop.pub"))

	defaultOut, err := runCmd(cwd, "\n", "octo", "secrets", "generate-identity")
	require.NoError(t, err)
	require.Contains(t, defaultOut, "Identity [default]: ")
	require.Contains(t, defaultOut, "created age identity in "+filepath.Join(cfgHome, "octocompose", "identities", "default.key"))
	require.FileExists(t, filepath.Join(cfgHome, "octocompose", "recipients", "default.pub"))

	// In a deployment the recipient is also pinned to octocompose/recipients/<name>.pub.
	deployDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"),
		[]byte("name: plain\nservices:\n  app:\n    image: docker.io/library/nginx:1.27\n"), 0o600))
	testutil.DeploymentRepo(t, deployDir)

	pinOut, err := runCmd(deployDir, "", "octo", "secrets", "generate-identity", "pinned")
	require.NoError(t, err)
	require.Contains(t, pinOut, "pinned recipient to octocompose/recipients/pinned.pub")

	pinnedBytes, err := os.ReadFile(filepath.Join(deployDir, "octocompose", "recipients", "pinned.pub"))
	require.NoError(t, err)
	hostPub, err := os.ReadFile(filepath.Join(cfgHome, "octocompose", "recipients", "pinned.pub"))
	require.NoError(t, err)
	require.Equal(t, strings.TrimSpace(string(hostPub))+"\n", string(pinnedBytes))

	// -P from elsewhere pins to that deployment and never writes next to the caller.
	elsewhere := t.TempDir()
	ppOut, err := runCmd(elsewhere, "", "-P", deployDir, "octo", "secrets", "generate-identity", "remote")
	require.NoError(t, err)
	require.Contains(t, ppOut, "pinned recipient to octocompose/recipients/remote.pub")
	require.FileExists(t, filepath.Join(deployDir, "octocompose", "recipients", "remote.pub"))
	require.NoDirExists(t, filepath.Join(elsewhere, "octocompose"))

	// Pinning next to classic recipients warns: age cannot encrypt for a mixed set.
	classicID, err := age.GenerateX25519Identity() //nolint:staticcheck // classic recipient for the mix test
	require.NoError(t, err)
	mixDeploy := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(mixDeploy, "compose.yaml"),
		[]byte("name: plain\nservices:\n  app:\n    image: docker.io/library/nginx:1.27\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(mixDeploy, "octocompose", "recipients"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(mixDeploy, "octocompose", "recipients", "yubi.pub"),
		[]byte(classicID.Recipient().String()+"\n"), 0o600))
	testutil.DeploymentRepo(t, mixDeploy)

	mixOut, err := runCmd(mixDeploy, "", "octo", "secrets", "generate-identity", "mix")
	require.NoError(t, err)
	require.Contains(t, mixOut, "note: recipients mix post-quantum and classic age keys")
	require.Contains(t, mixOut, "post-quantum: mix.pub")
	require.Contains(t, mixOut, "classic: yubi.pub")

	// --classic generates an X25519 identity that joins a classic (hardware) deployment
	// without triggering the mix note.
	classicDeploy := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(classicDeploy, "compose.yaml"),
		[]byte("name: plain\nservices:\n  app:\n    image: docker.io/library/nginx:1.27\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(classicDeploy, "octocompose", "recipients"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(classicDeploy, "octocompose", "recipients", "yubi.pub"),
		[]byte(classicID.Recipient().String()+"\n"), 0o600))
	testutil.DeploymentRepo(t, classicDeploy)

	classicOut, err := runCmd(classicDeploy, "", "octo", "secrets", "generate-identity", "--classic", "member")
	require.NoError(t, err)
	require.Contains(t, classicOut, "pinned recipient to octocompose/recipients/member.pub")
	require.NotContains(t, classicOut, "note:")

	memberPub, err := os.ReadFile(filepath.Join(classicDeploy, "octocompose", "recipients", "member.pub"))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(strings.TrimSpace(string(memberPub)), "age1"))
	require.False(t, strings.Contains(string(memberPub), "age1pq1"), "expected a classic age1 recipient")

	// An existing identity and an invalid name are rejected.
	_, err = runCmd(cwd, "", "octo", "secrets", "generate-identity", "work")
	require.Error(t, err)
	require.Contains(t, err.Error(), "identity work already exists")

	_, err = runCmd(cwd, "", "octo", "secrets", "generate-identity", "a/b")
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid identity name")
	require.NoFileExists(t, filepath.Join(cfgHome, "octocompose", "identities", "a.key"))
}
