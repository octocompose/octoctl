package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/secrets"
	"github.com/octocompose/octoctl/internal/trust"
)

func genTestSSHKeyPair(t *testing.T, dir string, name string) (string, string) {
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

	return privPath, pubLine
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, string(out))
	return strings.TrimSpace(string(out))
}

func TestAuthorInitAndPushLifecycle(t *testing.T) {
	keysDir := t.TempDir()
	privPath, pubLine := genTestSSHKeyPair(t, keysDir, "maint")
	untrustedPriv, _ := genTestSSHKeyPair(t, keysDir, "untrusted")

	base := t.TempDir()
	bareOrigin := filepath.Join(base, "origin.git")
	repoDir := filepath.Join(base, "charts")
	require.NoError(t, os.MkdirAll(bareOrigin, 0o750))
	runTestGit(t, bareOrigin, "init", "--bare", "-b", "main")

	runOcto := func(cwd string, args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, append([]string{"octo"}, args...))
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), err
	}

	// 1. Scaffold charts monorepo root.
	out, err := runOcto(base, "init", "--charts", repoDir)
	require.NoError(t, err)
	require.Contains(t, out, "initialized charts repository")
	require.FileExists(t, filepath.Join(repoDir, "cue.mod", "module.cue"))

	// Set up git repo + trusted signer + remote.
	runTestGit(t, repoDir, "init", "-b", "main")
	runTestGit(t, repoDir, "config", "user.name", "Maintainer")
	runTestGit(t, repoDir, "config", "user.email", "maint@example.com")
	runTestGit(t, repoDir, "config", "gpg.format", "ssh")
	runTestGit(t, repoDir, "config", "user.signingkey", privPath)
	runTestGit(t, repoDir, "remote", "add", "origin", bareOrigin)
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "maint/key1.pub", pubLine))
	runTestGit(t, repoDir, "add", "cue.mod", "signers")
	runTestGit(t, repoDir, "commit", "-S", "-m", "chore: bootstrap repo")
	runTestGit(t, repoDir, "push", "-u", "origin", "main")

	// 2. Scaffold a new chart and bump revision + version.
	v1r1 := filepath.Join(repoDir, "apps", "myapp", "v1.0.0", "r1")
	out, err = runOcto(repoDir, "init", "--chart", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "initialized chart myapp (v1.0.0/r1)")

	out, err = runOcto(repoDir, "init", "--version", v1r1, "r2")
	require.NoError(t, err)
	require.Contains(t, out, "v1.0.0/r2")
	require.FileExists(t, filepath.Join(repoDir, "apps", "myapp", "v1.0.0", "r2", "chart.cue"))

	out, err = runOcto(repoDir, "init", "--version", v1r1, "v1.1.0/r1")
	require.NoError(t, err)
	require.Contains(t, out, "v1.1.0/r1")
	chartCue, err := os.ReadFile(filepath.Join(repoDir, "apps", "myapp", "v1.1.0", "r1", "chart.cue"))
	require.NoError(t, err)
	require.Contains(t, string(chartCue), `"1.1.0"`)

	// 3. Dry-run push validates without committing; real push signs and pushes to origin.
	out, err = runOcto(repoDir, "push", "--dry-run", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "dry-run ok")

	out, err = runOcto(repoDir, "push", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "published apps/myapp/v1.0.0/r1")

	// Verify pushed commit on bare origin is validly SSH-signed by maint.
	originHead := runTestGit(t, bareOrigin, "rev-parse", "refs/heads/main")
	repoSigners, err := trust.LoadSigners(filepath.Join(repoDir, "signers"))
	require.NoError(t, err)
	_, err = trust.VerifyCommit(context.Background(), bareOrigin, originHead, repoSigners)
	require.NoError(t, err)

	// 4. Re-pushing the same immutable version dir fails with errAlreadyPublished.
	_, err = runOcto(repoDir, "push", v1r1)
	require.ErrorIs(t, err, errAlreadyPublished)

	// 5. Pushing with an untrusted signing key fails with trust.ErrUntrustedSigner.
	runTestGit(t, repoDir, "config", "user.signingkey", untrustedPriv)
	_, err = runOcto(repoDir, "push", "--dry-run", filepath.Join(repoDir, "apps", "myapp", "v1.0.0", "r2"))
	require.ErrorIs(t, err, trust.ErrUntrustedSigner)
	runTestGit(t, repoDir, "config", "user.signingkey", privPath)

	// 6. Publishing a package auto-updates library/<pkg>/v<major>/ and library/<pkg>/latest/.
	pkgV1 := filepath.Join(repoDir, "packages", "redis", "v7.4.0", "r1")
	require.NoError(t, os.MkdirAll(pkgV1, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(pkgV1, "redis.cue"), []byte(`package redis

#Service: {
	image: *"docker.io/library/redis:7.4.0" | string
	...
}
`), 0o600))

	out, err = runOcto(repoDir, "push", pkgV1)
	require.NoError(t, err)
	require.Contains(t, out, "published packages/redis/v7.4.0/r1")

	libV7, err := os.ReadFile(filepath.Join(repoDir, "library", "redis", "v7", "redis.cue"))
	require.NoError(t, err)
	require.Contains(t, string(libV7), "github.com/octocompose/charts/packages/redis/v7.4.0/r1:redis")
	libLatest, err := os.ReadFile(filepath.Join(repoDir, "library", "redis", "latest", "redis.cue"))
	require.NoError(t, err)
	require.Contains(t, string(libLatest), "github.com/octocompose/charts/packages/redis/v7.4.0/r1:redis")

	// Publishing v7.4.1/r1 updates both library pointers.
	pkgV2 := filepath.Join(repoDir, "packages", "redis", "v7.4.1", "r1")
	require.NoError(t, os.MkdirAll(pkgV2, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(pkgV2, "redis.cue"), []byte(`package redis

#Service: {
	image: *"docker.io/library/redis:7.4.1" | string
	...
}
`), 0o600))

	_, err = runOcto(repoDir, "push", pkgV2)
	require.NoError(t, err)
	libV7, err = os.ReadFile(filepath.Join(repoDir, "library", "redis", "v7", "redis.cue"))
	require.NoError(t, err)
	require.Contains(t, string(libV7), "packages/redis/v7.4.1/r1:redis")
}

func TestUserInitRemoteSignedChartYAMLAndCUE(t *testing.T) {
	keysDir := t.TempDir()
	privPath, pubLine := genTestSSHKeyPair(t, keysDir, "maint")

	ageID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", ageID.Recipient().String())
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")

	// Build a real SSH-signed chart repo mirror.
	mirrorDir := t.TempDir()
	runTestGit(t, mirrorDir, "init", "-b", "main")
	runTestGit(t, mirrorDir, "config", "user.name", "Maintainer")
	runTestGit(t, mirrorDir, "config", "user.email", "maint@example.com")
	runTestGit(t, mirrorDir, "config", "gpg.format", "ssh")
	runTestGit(t, mirrorDir, "config", "user.signingkey", privPath)

	require.NoError(t, os.MkdirAll(filepath.Join(mirrorDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, "cue.mod", "module.cue"),
		[]byte("module: \"github.com/octocompose/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	require.NoError(t, trust.WriteSigner(filepath.Join(mirrorDir, "signers"), "maint/key1.pub", pubLine))

	chartVerDir := filepath.Join(mirrorDir, "apps", "demo", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(chartVerDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(chartVerDir, "chart.cue"), []byte(`package demo
meta: {
	name: "demo"
	appVersion: "1.0.0"
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartVerDir, "config.cue"), []byte(`package demo
values: {
	public_uri: string & =~"^https?://"
	port: *8080 | int & >0 & <=65535
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartVerDir, "services.cue"), []byte(`package demo
secrets: {
	app_key: {
		file: *"./secrets/app_key" | string
		"x-octocompose": generate: "urlsafe:32"
	}
	smtp_pass: {
		file: *"./secrets/smtp_pass" | string
		"x-octocompose": prompt: "SMTP password"
	}
}
services: web: {
	image: *"docker.io/library/nginx:1.27" | string
	ports: ["\(values.port):80"]
	secrets: ["app_key", "smtp_pass"]
	environment: PUBLIC_URI: values.public_uri
}
`), 0o600))

	runTestGit(t, mirrorDir, "add", "-A")
	runTestGit(t, mirrorDir, "commit", "-S", "-m", "release demo v1.0.0/r1")
	rev := runTestGit(t, mirrorDir, "rev-parse", "HEAD")

	// Global config pointing github.com/octocompose/charts to our local mirror.
	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      github.com/octocompose/charts: "+mirrorDir+"\n"), 0o600))

	cacheDir := t.TempDir()
	deployDir := filepath.Join(t.TempDir(), "my-demo")

	// Interactive inputs: TOFU y, format yaml, project my-demo, operator incus, incus remote prod-host, public_uri, smtp_pass.
	answers := strings.Join([]string{
		"y",
		"yaml",
		"my-demo",
		"incus",
		"prod-host",
		"https://demo.example.com",
		"smtp-secret-value",
	}, "\n") + "\n"

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(t.TempDir(), []string{
		"octo", "init", "--cache-dir", cacheDir,
		"github.com/octocompose/charts/apps/demo@v1.0.0", deployDir,
	})
	eng.GlobalConfigPath = globalCfg
	eng.In = strings.NewReader(answers)
	eng.Out = &out
	eng.Err = &errBuf

	require.NoError(t, run(context.Background(), eng))
	require.Contains(t, out.String(), "initialized deployment in "+deployDir+" (target: default@incus)")

	// Verify pins, signers, operator var, .gitignore, compose.yaml, and encrypted .age secrets.
	pin, err := git.ReadSourcePin(deployDir, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, rev, pin.Revision)

	pinnedVer, err := git.ReadTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", pinnedVer.String())

	remoteVar, err := octo.ReadVar(filepath.Join(deployDir, "octocompose", "targets", "default@incus"), "remote")
	require.NoError(t, err)
	require.Equal(t, "prod-host", remoteVar)

	composeBytes, err := os.ReadFile(filepath.Join(deployDir, "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(composeBytes), "name: my-demo")
	require.Contains(t, string(composeBytes), "chart: github.com/octocompose/charts/apps/demo")
	require.Contains(t, string(composeBytes), "public_uri: \"https://demo.example.com\"")
	require.Contains(t, string(composeBytes), "# port: 8080")

	gitignoreBytes, err := os.ReadFile(filepath.Join(deployDir, ".gitignore"))
	require.NoError(t, err)
	require.Contains(t, string(gitignoreBytes), "builds/")
	require.Contains(t, string(gitignoreBytes), "octocompose/")

	// Decrypt generated & prompted secrets using our age identity.
	resAppKey, err := secrets.Resolve(deployDir, "default@incus", "./secrets/app_key")
	require.NoError(t, err)
	plainAppKey, err := secrets.ReadSecret(resAppKey, []age.Identity{ageID})
	require.NoError(t, err)
	require.Len(t, string(plainAppKey), 32)

	resSMTP, err := secrets.Resolve(deployDir, "default@incus", "./secrets/smtp_pass")
	require.NoError(t, err)
	plainSMTP, err := secrets.ReadSecret(resSMTP, []age.Identity{ageID})
	require.NoError(t, err)
	require.Equal(t, "smtp-secret-value", string(plainSMTP))

	// Render the freshly initialized deployment end-to-end!
	rendered, err := render.Build(context.Background(), render.Options{
		Cwd:              deployDir,
		Target:           "default@incus",
		GlobalConfigPath: globalCfg,
		CacheDir:         cacheDir,
		IdentityOptions:  &secrets.IdentityOptions{InlineKey: ageID.String()},
	})
	require.NoError(t, err)
	require.Equal(t, "my-demo", rendered.Project)
	require.Contains(t, string(rendered.YAML), "PUBLIC_URI: https://demo.example.com")

	// Also verify --format cue generates a valid compose.cue deployment.
	cueDeployDir := filepath.Join(t.TempDir(), "my-cue-demo")
	cueAnswers := strings.Join([]string{
		"my-cue-demo",
		"podman",
		"",
		"https://cue.example.com",
		"",
	}, "\n") + "\n"

	var cueOut bytes.Buffer
	engCue := octo.NewEngine(t.TempDir(), []string{
		"octo", "init", "--yes", "--format", "cue", "--cache-dir", cacheDir,
		"github.com/octocompose/charts/apps/demo@v1.0.0/r1", cueDeployDir,
	})
	engCue.GlobalConfigPath = globalCfg
	engCue.In = strings.NewReader(cueAnswers)
	engCue.Out = &cueOut
	engCue.Err = &bytes.Buffer{}

	require.NoError(t, run(context.Background(), engCue))
	require.FileExists(t, filepath.Join(cueDeployDir, "compose.cue"))

	cueRendered, err := render.Build(context.Background(), render.Options{
		Cwd:              cueDeployDir,
		Target:           "default@podman",
		GlobalConfigPath: globalCfg,
		CacheDir:         cacheDir,
		DryRun:           true,
	})
	require.NoError(t, err)
	require.Equal(t, "my-cue-demo", cueRendered.Project)
	require.Contains(t, string(cueRendered.YAML), "PUBLIC_URI: https://cue.example.com")
}

func TestOctoInitLocalChartRebasesRelativePath(t *testing.T) {
	workDir := t.TempDir()
	chartDir := filepath.Join(workDir, "charts", "demo", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(chartDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"), []byte(`package demo
meta: {
	name: "demo"
	appVersion: "1.0.0"
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "config.cue"), []byte(`package demo
values: {
	host: *"local.example.com" | string
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "services.cue"), []byte(`package demo
services: web: {
	image: "docker.io/library/nginx:1.27"
	environment: HOST: values.host
}
`), 0o600))

	deployDir := filepath.Join(t.TempDir(), "my-local-deploy")
	answers := strings.Join([]string{
		"yaml",
		"local-demo",
		"podman",
		"",
		"",
	}, "\n") + "\n"

	var out bytes.Buffer
	eng := octo.NewEngine(workDir, []string{"octo", "init", "./charts/demo/v1.0.0/r1", deployDir})
	eng.GlobalConfigPath = ""
	eng.In = strings.NewReader(answers)
	eng.Out = &out
	eng.Err = &bytes.Buffer{}

	require.NoError(t, run(context.Background(), eng))

	composeBytes, err := os.ReadFile(filepath.Join(deployDir, "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(composeBytes), "chart: ../")
	require.NotContains(t, string(composeBytes), "chart: ./charts/demo/v1.0.0/r1")

	rendered, err := render.Build(context.Background(), render.Options{
		Cwd:    deployDir,
		Target: "default@podman",
		DryRun: true,
	})
	require.NoError(t, err)
	require.Equal(t, "local-demo", rendered.Project)
	require.Contains(t, string(rendered.YAML), "HOST: local.example.com")
}
