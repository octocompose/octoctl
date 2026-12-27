package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/octocompose/octoctl/internal/shared"

	"filippo.io/age"
	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/publish"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/secrets"
	"github.com/octocompose/octoctl/internal/testutil"
)

func TestAuthorInitAndPushLifecycle(t *testing.T) {
	testutil.GitIdentity(t)

	keysDir := t.TempDir()
	privPath, pubLine := testutil.GenSSHKeyPair(t, keysDir, "maint")
	untrustedPriv, _ := testutil.GenSSHKeyPair(t, keysDir, "untrusted")

	base := t.TempDir()
	bareOrigin := filepath.Join(base, "origin.git")
	repoDir := filepath.Join(base, "charts")
	require.NoError(t, os.MkdirAll(bareOrigin, 0o750))
	testutil.RunGit(t, bareOrigin, "init", "--bare", "-b", "main")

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
	out, err := runOcto(base, "chart", "init", "--repo", repoDir)
	require.NoError(t, err)
	require.Contains(t, out, "initialized charts repository")
	require.FileExists(t, filepath.Join(repoDir, "cue.mod", "module.cue"))

	// Set up git repo + trusted signer + remote.
	testutil.RunGit(t, repoDir, "init", "-b", "main")
	testutil.RunGit(t, repoDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, repoDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, repoDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, repoDir, "config", "user.signingkey", privPath)
	testutil.RunGit(t, repoDir, "remote", "add", "origin", bareOrigin)
	testutil.WriteSigningKey(t, repoDir, "maintainer", pubLine)
	testutil.RunGit(t, repoDir, "add", "cue.mod", "signing")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "chore: bootstrap repo")
	testutil.RunGit(t, repoDir, "push", "-u", "origin", "main")

	// 2. Scaffold a new chart and bump revision + version.
	v1r1 := filepath.Join(repoDir, "apps", "myapp", "v1.0.0", "r1")
	out, err = runOcto(repoDir, "chart", "init", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "initialized chart myapp (v1.0.0/r1)")

	out, err = runOcto(repoDir, "chart", "version", v1r1, "r2")
	require.NoError(t, err)
	require.Contains(t, out, "v1.0.0/r2")
	require.FileExists(t, filepath.Join(repoDir, "apps", "myapp", "v1.0.0", "r2", "chart.cue"))

	out, err = runOcto(repoDir, "chart", "version", v1r1, "v1.1.0/r1")
	require.NoError(t, err)
	require.Contains(t, out, "v1.1.0/r1")
	chartCue, err := os.ReadFile(filepath.Join(repoDir, "apps", "myapp", "v1.1.0", "r1", "chart.cue"))
	require.NoError(t, err)
	require.Contains(t, string(chartCue), `"1.1.0"`)

	// 3. Dry-run push validates without committing; real push signs, pushes a
	// publish branch (default branch untouched), and prints a manual-PR hint
	// because a file:// remote has no detectable forge.
	out, err = runOcto(repoDir, "chart", "push", "--dry-run", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "validated example examples/default/values.yaml")
	require.Contains(t, out, "dry-run ok")

	out, err = runOcto(repoDir, "chart", "push", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "pushed octo/apps/myapp/v1.0.0/r1")
	require.Contains(t, out, "open a PR from it manually")

	// The default branch is untouched; the publish branch holds the signed commit.
	mainHead := testutil.RunGit(t, bareOrigin, "rev-parse", "refs/heads/main")
	publishRef := "refs/heads/octo/apps/myapp/v1.0.0/r1"
	publishHead := testutil.RunGit(t, bareOrigin, "rev-parse", publishRef)
	require.NotEqual(t, mainHead, publishHead)
	cfg := octogit.Config{Dir: bareOrigin}
	_, err = octogit.Verify(context.Background(), cfg, "", publishHead)
	require.NoError(t, err)

	// The local checkout is untouched: still on main, no publish branch, and
	// the version dir still in the working tree.
	require.Equal(t, "main", strings.TrimSpace(testutil.RunGit(t, repoDir, "symbolic-ref", "--short", "HEAD")))
	require.Empty(t, testutil.RunGit(t, repoDir, "branch", "--list", "octo/*"))
	require.DirExists(t, v1r1)

	// 4. Re-push before merge updates the same branch (idempotent, no error);
	// once the version lands on the default branch, push fails publish.ErrAlreadyPublished.
	out, err = runOcto(repoDir, "chart", "push", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "pushed octo/apps/myapp/v1.0.0/r1")
	testutil.RunGit(t, bareOrigin, "update-ref", "refs/heads/main", publishHead)
	_, err = runOcto(repoDir, "chart", "push", v1r1)
	require.ErrorIs(t, err, publish.ErrAlreadyPublished)

	// 5. Pushing with an untrusted signing key fails with octogit.ErrUntrustedSigner.
	testutil.RunGit(t, repoDir, "config", "user.signingkey", untrustedPriv)
	_, err = runOcto(repoDir, "chart", "push", "--dry-run", filepath.Join(repoDir, "apps", "myapp", "v1.0.0", "r2"))
	require.ErrorIs(t, err, octogit.ErrUntrustedSigner)
	testutil.RunGit(t, repoDir, "config", "user.signingkey", privPath)
}

func TestUserInitRemoteSignedChartYAMLAndCUE(t *testing.T) {
	testutil.GitIdentity(t)
	keysDir := t.TempDir()
	privPath, pubLine := testutil.GenSSHKeyPair(t, keysDir, "maint")

	ageID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", ageID.Recipient().String())
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")

	// Build a real SSH-signed chart repo mirror.
	mirrorDir := t.TempDir()
	testutil.RunGit(t, mirrorDir, "init", "-b", "main")
	testutil.RunGit(t, mirrorDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, mirrorDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, mirrorDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, mirrorDir, "config", "user.signingkey", privPath)

	require.NoError(t, os.MkdirAll(filepath.Join(mirrorDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, "cue.mod", "module.cue"),
		[]byte("module: \"github.com/octocompose/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	testutil.WriteSigningKey(t, mirrorDir, "maintainer", pubLine)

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
	ports: ["\(values.port):80"]
	secrets: ["app_key", "smtp_pass"]
	environment: PUBLIC_URI: values.public_uri
}
`), 0o600))

	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "release demo v1.0.0/r1")
	rev := testutil.RunGit(t, mirrorDir, "rev-parse", "HEAD")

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
		"auto",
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
	pin, err := shared.ReadSourcePin(deployDir, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, rev, pin.Revision)
	require.Len(t, pin.SignersHash, 40)

	pinnedVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", pinnedVer.String())

	remoteVar, err := octo.ReadVar(filepath.Join(deployDir, "octocompose", "targets", "default@incus"), "remote")
	require.NoError(t, err)
	require.Equal(t, "prod-host", remoteVar)

	composeBytes, err := os.ReadFile(filepath.Join(deployDir, "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(composeBytes), "name: my-demo")
	require.Contains(t, string(composeBytes), "- chart: github.com/octocompose/charts/apps/demo")
	require.Contains(t, string(composeBytes), "public_uri: \"https://demo.example.com\"")
	require.Contains(t, string(composeBytes), "# port: 8080")

	gitignoreBytes, err := os.ReadFile(filepath.Join(deployDir, ".gitignore"))
	require.NoError(t, err)
	require.Contains(t, string(gitignoreBytes), "builds/")
	require.Contains(t, string(gitignoreBytes), "octocompose/")

	// Decrypt generated & prompted secrets using our age identity.
	resAppKey, err := secrets.Resolve(deployDir, "default@incus", "./octocompose/secrets/app_key")
	require.NoError(t, err)
	plainAppKey, err := secrets.ReadSecret(resAppKey, []age.Identity{ageID})
	require.NoError(t, err)
	require.Len(t, string(plainAppKey), 32)

	resSMTP, err := secrets.Resolve(deployDir, "default@incus", "./octocompose/secrets/smtp_pass")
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
	testutil.GitIdentity(t)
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
	require.Contains(t, string(composeBytes), "- chart: ../")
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

func TestOctoInitPromptDefaults(t *testing.T) {
	testutil.GitIdentity(t)
	workDir := t.TempDir()
	chartDir := filepath.Join(workDir, "charts", "demo", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(chartDir, 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(workDir, "charts", "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "charts", "cue.mod", "module.cue"),
		[]byte("module: \"example.com/demo/charts\"\nlanguage: {\n\tversion: \"v0.18.0\"\n}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"),
		[]byte("package demo\n\nmeta: {\n\tname: \"demo\"\n\tappVersion: \"1.0.0\"\n}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "config.cue"), []byte(`package demo

values: {
	public_uri: string & =~"^https?://" @init(default="http://localhost:9001")
	port:       *9001 | int & >0 & <=65535 @init(prompt)
	silent:     *"keep-commented" | string
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "services.cue"), []byte(`package demo

services: {
	app: {
		image: *"docker.io/library/nginx:1.27" | string
		environment: {
			PUBLIC_URI: values.public_uri
			PORT:       "\(values.port)"
			SILENT:     values.silent
		}
	}
}
`), 0o600))

	deployDir := filepath.Join(workDir, "deploy")
	// Format, project, operator, podman connection, accept default public_uri, accept default port.
	answers := strings.Join([]string{
		"yaml",
		"prompt-demo",
		"podman",
		"local",
		"",
		"",
	}, "\n") + "\n"

	var out bytes.Buffer
	eng := octo.NewEngine(workDir, []string{"octo", "init", "./charts/demo/v1.0.0/r1", deployDir})
	eng.GlobalConfigPath = ""
	eng.In = strings.NewReader(answers)
	eng.Out = &out
	eng.Err = &bytes.Buffer{}

	err := run(context.Background(), eng)
	require.NoError(t, err)

	promptOut := out.String()
	require.Contains(t, promptOut, "values.public_uri [http://localhost:9001]: ")
	require.Contains(t, promptOut, "values.port [9001]: ")
	require.NotContains(t, promptOut, "values.silent")
	require.DirExists(t, filepath.Join(deployDir, "octocompose", "targets", "default@podman"))

	rendered, err := render.Build(context.Background(), render.Options{
		Cwd:    deployDir,
		Target: "default@podman",
		DryRun: true,
	})
	require.NoError(t, err)
	require.Contains(t, string(rendered.YAML), "PUBLIC_URI: http://localhost:9001")
	require.Contains(t, string(rendered.YAML), "PORT: \"9001\"")
	require.Contains(t, string(rendered.YAML), "SILENT: keep-commented")
}

func TestOctoInitPromptOnGate(t *testing.T) {
	testutil.GitIdentity(t)
	workDir := t.TempDir()
	chartDir := filepath.Join(workDir, "charts", "demo", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(chartDir, 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(workDir, "charts", "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "charts", "cue.mod", "module.cue"),
		[]byte("module: \"example.com/demo/charts\"\nlanguage: {\n\tversion: \"v0.18.0\"\n}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"),
		[]byte("package demo\n\nmeta: {\n\tname: \"demo\"\n\tappVersion: \"1.0.0\"\n}\n"), 0o600))
	// aaa_gated sorts before its dependency zzz_enabled, so gating only works
	// when the walker defers fields until their "on" path is answered.
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "config.cue"), []byte(`package demo

values: {
	aaa_gated:   string @init(on="values.zzz_enabled")
	zzz_enabled: *false | bool @init(prompt)
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "services.cue"), []byte(`package demo

services: {
	app: image: *"docker.io/library/nginx:1.27" | string
}
`), 0o600))

	run := func(t *testing.T, deployDir string, zzzAnswer string, extraAnswers ...string) (string, []byte) {
		answers := strings.Join(append([]string{
			"yaml",
			"prompt-demo",
			"podman",
			"local",
			zzzAnswer,
		}, extraAnswers...), "\n") + "\n"

		var out bytes.Buffer
		eng := octo.NewEngine(workDir, []string{"octo", "init", "./charts/demo/v1.0.0/r1", deployDir})
		eng.GlobalConfigPath = ""
		eng.In = strings.NewReader(answers)
		eng.Out = &out
		eng.Err = &bytes.Buffer{}

		err := run(context.Background(), eng)
		require.NoError(t, err)

		compose, err := os.ReadFile(filepath.Join(deployDir, "compose.yaml"))
		require.NoError(t, err)
		return out.String(), compose
	}

	t.Run("gate off comments the dependent field", func(t *testing.T) {
		deployDir := filepath.Join(workDir, "deploy-off")
		promptOut, compose := run(t, deployDir, "")
		require.Contains(t, promptOut, "values.zzz_enabled [false]: ")
		require.NotContains(t, promptOut, "values.aaa_gated")
		require.Contains(t, string(compose), "# aaa_gated:")
	})

	t.Run("gate on prompts the dependent field", func(t *testing.T) {
		deployDir := filepath.Join(workDir, "deploy-on")
		promptOut, compose := run(t, deployDir, "true", "gated-value")
		require.Contains(t, promptOut, "values.zzz_enabled [false]: ")
		require.Contains(t, promptOut, "values.aaa_gated: ")
		require.Contains(t, string(compose), "aaa_gated: gated-value")
	})
}

func TestOctoInitPromptClearsStringDefault(t *testing.T) {
	testutil.GitIdentity(t)
	for _, answer := range []string{"''", `""`} {
		t.Run(answer, func(t *testing.T) {
			workDir := t.TempDir()
			chartDir := filepath.Join(workDir, "charts", "demo", "v1.0.0", "r1")
			require.NoError(t, os.MkdirAll(chartDir, 0o750))
			require.NoError(t, os.MkdirAll(filepath.Join(workDir, "charts", "cue.mod"), 0o750))
			require.NoError(t, os.WriteFile(filepath.Join(workDir, "charts", "cue.mod", "module.cue"),
				[]byte("module: \"example.com/demo/charts\"\nlanguage: {\n\tversion: \"v0.18.0\"\n}\n"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"),
				[]byte("package demo\n\nmeta: {\n\tname: \"demo\"\n\tappVersion: \"1.0.0\"\n}\n"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(chartDir, "config.cue"), []byte(`package demo

values: {
	prefix: *"demo-" | string @init(prompt)
}
`), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(chartDir, "services.cue"), []byte(`package demo

services: "\(values.prefix)app": {
	image: *"docker.io/library/nginx:1.27" | string
}
`), 0o600))

			deployDir := filepath.Join(workDir, "deploy")
			// Format, project, operator, podman connection, then the cleared prefix.
			answers := strings.Join([]string{"yaml", "clear-demo", "podman", "local", answer}, "\n") + "\n"

			var out bytes.Buffer
			eng := octo.NewEngine(workDir, []string{"octo", "init", "./charts/demo/v1.0.0/r1", deployDir})
			eng.GlobalConfigPath = ""
			eng.In = strings.NewReader(answers)
			eng.Out = &out
			eng.Err = &bytes.Buffer{}

			require.NoError(t, run(context.Background(), eng))
			require.Contains(t, out.String(), `values.prefix ("" for empty) [demo-]: `)

			composeBytes, err := os.ReadFile(filepath.Join(deployDir, "compose.yaml"))
			require.NoError(t, err)
			require.Contains(t, string(composeBytes), "prefix: \"\"")

			rendered, err := render.Build(context.Background(), render.Options{
				Cwd:    deployDir,
				Target: "default@podman",
				DryRun: true,
			})
			require.NoError(t, err)
			require.Contains(t, string(rendered.YAML), "\n  app:\n")
		})
	}
}

func TestOctoInitGuidesOrCreatesAgeIdentity(t *testing.T) {
	testutil.GitIdentity(t)
	makeChart := func(t *testing.T) (string, string) {
		t.Helper()
		workDir := t.TempDir()
		chartDir := filepath.Join(workDir, "charts", "sec", "v1.0.0", "r1")
		require.NoError(t, os.MkdirAll(chartDir, 0o750))
		require.NoError(t, os.MkdirAll(filepath.Join(workDir, "charts", "cue.mod"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "charts", "cue.mod", "module.cue"),
			[]byte("module: \"example.com/sec/charts\"\nlanguage: {\n\tversion: \"v0.18.0\"\n}\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"),
			[]byte("package sec\n\nmeta: {\n\tname: \"sec\"\n\tappVersion: \"1.0.0\"\n}\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(chartDir, "services.cue"), []byte(`package sec

secrets: {
	api_token: {
		file: *"./octocompose/secrets/api_token" | string
		"x-octocompose": generate: "urlsafe:32"
	}
}

services: {
	app: {
		image: *"docker.io/library/nginx:1.27" | string
		secrets: ["api_token"]
	}
}
`), 0o600))
		return workDir, "./charts/sec/v1.0.0/r1"
	}

	t.Run("creates identity when accepted", func(t *testing.T) {
		cfgHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", "")
		t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
		t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")

		workDir, chartRef := makeChart(t)
		deployDir := filepath.Join(workDir, "deploy")
		// Format, project, operator, podman connection, accept generating age identity.
		answers := strings.Join([]string{"yaml", "sec-demo", "podman", "local", "y"}, "\n") + "\n"

		var out bytes.Buffer
		eng := octo.NewEngine(workDir, []string{"octo", "init", chartRef, deployDir})
		eng.GlobalConfigPath = ""
		eng.In = strings.NewReader(answers)
		eng.Out = &out
		eng.Err = &bytes.Buffer{}

		err := run(context.Background(), eng)
		require.NoError(t, err)

		idPath := filepath.Join(cfgHome, "octocompose", "identities", "default.key")
		recPath := filepath.Join(cfgHome, "octocompose", "recipients", "default.pub")
		require.FileExists(t, idPath)
		require.FileExists(t, recPath)
		require.FileExists(t, filepath.Join(deployDir, "octocompose", "recipients", "default.pub"))
		require.FileExists(t, filepath.Join(deployDir, "octocompose", "secrets", "api_token.age"))
		require.Contains(t, out.String(), "Encrypting secrets for 1 recipient(s):")
		require.Contains(t, out.String(), "pinned recipient to octocompose/recipients/default.pub")

		// Render in full materialize mode to confirm the newly created identity decrypts the secret.
		rendered, err := render.Build(context.Background(), render.Options{
			Cwd:    deployDir,
			Target: "default@podman",
		})
		require.NoError(t, err)
		require.FileExists(t, filepath.Join(deployDir, "builds", "default@podman", rendered.Project, "secrets", "api_token"))
	})

	t.Run("prints instructions and finishes when declined", func(t *testing.T) {
		cfgHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", "")

		workDir, chartRef := makeChart(t)
		deployDir := filepath.Join(workDir, "deploy")
		answers := strings.Join([]string{"yaml", "sec-demo", "podman", "local", "n"}, "\n") + "\n"

		var out bytes.Buffer
		eng := octo.NewEngine(workDir, []string{"octo", "init", chartRef, deployDir})
		eng.GlobalConfigPath = ""
		eng.In = strings.NewReader(answers)
		eng.Out = &out
		eng.Err = &bytes.Buffer{}

		err := run(context.Background(), eng)
		require.NoError(t, err)
		require.Contains(t, out.String(), "Skipped secret encryption")
		require.FileExists(t, filepath.Join(deployDir, "compose.yaml"))
		require.FileExists(t, filepath.Join(deployDir, ".gitignore"))
		require.NoFileExists(t, filepath.Join(deployDir, "octocompose", "secrets", "api_token.age"))
	})

	t.Run("mixed recipients fail before pinning", func(t *testing.T) {
		cfgHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", "")
		t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
		t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")

		pqID, err := age.GenerateHybridIdentity()
		require.NoError(t, err)
		classicID, err := age.GenerateX25519Identity() //nolint:staticcheck // classic recipient for the mix test
		require.NoError(t, err)
		recDir := filepath.Join(cfgHome, "octocompose", "recipients")
		require.NoError(t, os.MkdirAll(recDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(recDir, "pq.pub"), []byte(pqID.Recipient().String()+"\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(recDir, "yubi.pub"), []byte(classicID.Recipient().String()+"\n"), 0o644))

		workDir, chartRef := makeChart(t)
		deployDir := filepath.Join(workDir, "deploy")

		var out bytes.Buffer
		eng := octo.NewEngine(workDir, []string{"octo", "init", "--yes", "--format", "yaml", "-o", "podman", chartRef, deployDir})
		eng.GlobalConfigPath = ""
		eng.In = strings.NewReader("sec-demo\n")
		eng.Out = &out
		eng.Err = &bytes.Buffer{}

		err = run(context.Background(), eng)
		require.ErrorIs(t, err, secrets.ErrMixedRecipients)
		require.Contains(t, err.Error(), "pq.pub")
		require.Contains(t, err.Error(), "yubi.pub")
		require.NoDirExists(t, filepath.Join(deployDir, "octocompose", "recipients"))
		require.NoFileExists(t, filepath.Join(deployDir, "octocompose", "secrets", "api_token.age"))
	})
}

func TestOctoInitForceAndDryRun(t *testing.T) {
	testutil.GitIdentity(t)
	workDir := t.TempDir()
	chartDir := filepath.Join(workDir, "charts", "demo", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(chartDir, 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(workDir, "charts", "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "charts", "cue.mod", "module.cue"),
		[]byte("module: \"example.com/demo/charts\"\nlanguage: {\n\tversion: \"v0.18.0\"\n}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"),
		[]byte("package demo\n\nmeta: {\n\tname: \"demo\"\n\tappVersion: \"1.0.0\"\n}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "services.cue"),
		[]byte("package demo\n\nservices: app: image: *\"docker.io/library/nginx:1.27\" | string\n"), 0o600))

	answers := strings.Join([]string{"yaml", "demo-app", "podman", "local"}, "\n") + "\n"

	runInit := func(args ...string) (string, error) {
		var out bytes.Buffer
		eng := octo.NewEngine(workDir, append([]string{"octo", "init"}, args...))
		eng.GlobalConfigPath = ""
		eng.In = strings.NewReader(answers)
		eng.Out = &out
		eng.Err = &bytes.Buffer{}
		err := run(context.Background(), eng)
		return out.String(), err
	}

	// 1. Existing non-empty directory fails without --force.
	deployDir := filepath.Join(workDir, "existing")
	require.NoError(t, os.MkdirAll(deployDir, 0o750))
	staleFile := filepath.Join(deployDir, "stale.txt")
	require.NoError(t, os.WriteFile(staleFile, []byte("keep"), 0o600))

	_, err := runInit("./charts/demo/v1.0.0/r1", deployDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "already exists and is not empty")
	require.FileExists(t, staleFile)

	// 2. --force --dry-run reports deletion and init without modifying disk.
	out, err := runInit("--force", "--dry-run", "./charts/demo/v1.0.0/r1", deployDir)
	require.NoError(t, err)
	require.Contains(t, out, "dry-run: would delete existing")
	require.Contains(t, out, "dry-run: would initialize deployment")
	require.FileExists(t, staleFile)
	require.NoFileExists(t, filepath.Join(deployDir, "compose.yaml"))

	// 3. -f deletes existing directory (removing stale.txt) and initializes cleanly.
	out, err = runInit("-f", "./charts/demo/v1.0.0/r1", deployDir)
	require.NoError(t, err)
	require.Contains(t, out, "initialized deployment")
	require.NoFileExists(t, staleFile)
	require.FileExists(t, filepath.Join(deployDir, "compose.yaml"))

	// 4. --dry-run on a non-existent directory leaves it uncreated.
	freshDir := filepath.Join(workDir, "fresh-dry")
	out, err = runInit("--dry-run", "./charts/demo/v1.0.0/r1", freshDir)
	require.NoError(t, err)
	require.Contains(t, out, "dry-run: would initialize deployment")
	require.NoDirExists(t, freshDir)
}

func TestOctoInitTargetOperatorFlags(t *testing.T) {
	testutil.GitIdentity(t)
	workDir := t.TempDir()
	chartDir := filepath.Join(workDir, "charts", "demo", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(chartDir, 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(workDir, "charts", "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "charts", "cue.mod", "module.cue"),
		[]byte("module: \"example.com/demo/charts\"\nlanguage: {\n\tversion: \"v0.18.0\"\n}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"),
		[]byte("package demo\n\nmeta: {\n\tname: \"demo\"\n\tappVersion: \"1.0.0\"\n}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "services.cue"),
		[]byte("package demo\n\nservices: app: image: *\"docker.io/library/nginx:1.27\" | string\n"), 0o600))

	runInit := func(args ...string) error {
		var out bytes.Buffer
		eng := octo.NewEngine(workDir, append([]string{"octo", "init"}, args...))
		eng.GlobalConfigPath = ""
		eng.In = strings.NewReader("demo-app\n")
		eng.Out = &out
		eng.Err = &bytes.Buffer{}
		return run(context.Background(), eng)
	}

	// -t <name>@<op> alone works and names the target.
	err := runInit("--yes", "--format", "yaml", "-t", "staging@docker", chartDir, filepath.Join(workDir, "staging"))
	require.NoError(t, err)
	require.DirExists(t, filepath.Join(workDir, "staging", "octocompose", "targets", "staging@docker"))

	// -t and -o cannot be combined, whatever side of @ the operator sits on.
	err = runInit("--yes", "--format", "yaml", "-t", "staging", "-o", "docker", chartDir, filepath.Join(workDir, "c1"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "cannot combine --target and --operator")
	err = runInit("--yes", "--format", "yaml", "-t", "staging@docker", "-o", "docker", chartDir, filepath.Join(workDir, "c2"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "cannot combine --target and --operator")

	// Malformed -t values are rejected instead of silently dropping a side.
	err = runInit("--yes", "--format", "yaml", "-t", "@docker", chartDir, filepath.Join(workDir, "c3"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid target")
	err = runInit("--yes", "--format", "yaml", "-t", "prod@", chartDir, filepath.Join(workDir, "c4"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid target")
}

func TestOctoInitAddTarget(t *testing.T) {
	testutil.GitIdentity(t)
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")

	repoDir, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      example.com/team/charts: "+repoDir+"\n"), 0o600))
	cacheDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheDir)

	newDeployment := func(t *testing.T) string {
		t.Helper()
		deployDir := filepath.Join(t.TempDir(), "stack")
		var out bytes.Buffer
		eng := octo.NewEngine(t.TempDir(), []string{
			"octo", "init", "--yes", "--format", "yaml", "--cache-dir", cacheDir,
			"-o", "incus", "example.com/team/charts/apps/demo@v1.0.0/r2", deployDir,
		})
		eng.GlobalConfigPath = globalCfg
		eng.In = strings.NewReader("stack\nhttps://demo.example.com\n")
		eng.Out = &out
		eng.Err = &bytes.Buffer{}
		require.NoError(t, run(context.Background(), eng))
		require.DirExists(t, filepath.Join(deployDir, "octocompose", "targets", "default@incus"))
		return deployDir
	}

	runOcto := func(cwd string, stdin string, args ...string) (string, error) {
		var out bytes.Buffer
		eng := octo.NewEngine(cwd, args)
		eng.GlobalConfigPath = globalCfg
		eng.In = strings.NewReader(stdin)
		eng.Out = &out
		eng.Err = &bytes.Buffer{}
		err := run(context.Background(), eng)
		return out.String(), err
	}

	unchanged := func(t *testing.T, deployDir string) {
		t.Helper()
		composeBytes, err := os.ReadFile(filepath.Join(deployDir, "compose.yaml"))
		require.NoError(t, err)
		require.Contains(t, string(composeBytes), "- chart: example.com/team/charts/apps/demo")
		ver, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo")
		require.NoError(t, err)
		require.Equal(t, "v1.0.0/r2", ver.String())
	}

	t.Run("same name copies pin", func(t *testing.T) {
		deployDir := newDeployment(t)
		// A higher pin on another name: the copy must prefer default@* over it.
		require.NoError(t, shared.WriteTargetVersion(deployDir, "staging@incus", "example.com/team/charts", "apps/demo",
			shared.Version{Semver: "v2.0.0", Revision: 3}))

		out, err := runOcto(deployDir, "", "-o", "podman", "octo", "init", "--yes")
		require.NoError(t, err)
		require.Contains(t, out, "initialized target default@podman in "+deployDir)
		require.Contains(t, out, "note: multiple default@* targets")

		ver, err := shared.ReadTargetVersion(deployDir, "default@podman", "example.com/team/charts", "apps/demo")
		require.NoError(t, err)
		require.Equal(t, "v1.0.0/r2", ver.String())
		unchanged(t, deployDir)

		out, err = runOcto(deployDir, "", "-o", "podman", "octo", "config", "validate")
		require.NoError(t, err)
		require.Contains(t, out, "valid (default@podman")
	})

	t.Run("new name copies pin", func(t *testing.T) {
		deployDir := newDeployment(t)
		out, err := runOcto(deployDir, "", "-t", "staging@docker", "octo", "init", "--yes")
		require.NoError(t, err)
		require.Contains(t, out, "initialized target staging@docker in "+deployDir)
		require.Contains(t, out, "note: first staging@* target")

		ver, err := shared.ReadTargetVersion(deployDir, "staging@docker", "example.com/team/charts", "apps/demo")
		require.NoError(t, err)
		require.Equal(t, "v1.0.0/r2", ver.String())
		unchanged(t, deployDir)
	})

	t.Run("operator var persisted", func(t *testing.T) {
		deployDir := newDeployment(t)
		_, err := runOcto(deployDir, "prod\n", "-t", "edge@incus", "octo", "init")
		require.NoError(t, err)

		remote, err := octo.ReadVar(filepath.Join(deployDir, "octocompose", "targets", "edge@incus"), "remote")
		require.NoError(t, err)
		require.Equal(t, "prod", remote)
		unchanged(t, deployDir)
	})

	t.Run("project directory flag", func(t *testing.T) {
		deployDir := newDeployment(t)
		out, err := runOcto(t.TempDir(), "", "-P", deployDir, "-o", "docker", "octo", "init", "--yes")
		require.NoError(t, err)
		require.Contains(t, out, "initialized target default@docker in "+deployDir)

		entries, err := os.ReadDir(filepath.Join(deployDir, "octocompose", "targets", "default@docker"))
		require.NoError(t, err)
		require.Len(t, entries, 1)
		require.Equal(t, "versions", entries[0].Name())
		unchanged(t, deployDir)
	})

	t.Run("standalone deployment", func(t *testing.T) {
		deployDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"),
			[]byte("name: plain\nservices:\n  app:\n    image: docker.io/library/nginx:1.27\n"), 0o600))
		testutil.DeploymentRepo(t, deployDir)

		out, err := runOcto(deployDir, "", "-o", "podman", "octo", "init", "--yes")
		require.NoError(t, err)
		require.Contains(t, out, "initialized target default@podman in "+deployDir)
		require.Contains(t, out, "note: first default@* target")

		targetDir := filepath.Join(deployDir, "octocompose", "targets", "default@podman")
		require.DirExists(t, targetDir)
		require.NoDirExists(t, filepath.Join(targetDir, "versions"))
	})

	t.Run("empty dir", func(t *testing.T) {
		_, err := runOcto(t.TempDir(), "", "-o", "podman", "octo", "init", "--yes")
		require.ErrorIs(t, err, config.ErrNotFound)
	})

	t.Run("existing target and force", func(t *testing.T) {
		deployDir := newDeployment(t)
		_, err := runOcto(deployDir, "", "-o", "podman", "octo", "init", "--yes")
		require.NoError(t, err)

		_, err = runOcto(deployDir, "", "-o", "podman", "octo", "init", "--yes")
		require.Error(t, err)
		require.Contains(t, err.Error(), "target default@podman already exists")

		stale := filepath.Join(deployDir, "octocompose", "targets", "default@podman", "stale.txt")
		require.NoError(t, os.WriteFile(stale, []byte("stale"), 0o600))

		out, err := runOcto(deployDir, "", "-o", "podman", "octo", "init", "--yes", "--force")
		require.NoError(t, err)
		require.Contains(t, out, "initialized target default@podman in "+deployDir)
		require.NoFileExists(t, stale)

		ver, err := shared.ReadTargetVersion(deployDir, "default@podman", "example.com/team/charts", "apps/demo")
		require.NoError(t, err)
		require.Equal(t, "v1.0.0/r2", ver.String())
		unchanged(t, deployDir)
	})

	t.Run("dry-run", func(t *testing.T) {
		deployDir := newDeployment(t)
		out, err := runOcto(deployDir, "", "-o", "docker", "octo", "init", "--dry-run", "--yes")
		require.NoError(t, err)
		require.Contains(t, out, "dry-run: would initialize target default@docker in "+deployDir)
		require.NoDirExists(t, filepath.Join(deployDir, "octocompose", "targets", "default@docker"))
		unchanged(t, deployDir)
	})

	t.Run("initTarget copies all version pins", func(t *testing.T) {
		deployDir := newDeployment(t)
		require.NoError(t, shared.WriteTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/second",
			shared.Version{Semver: "v1.1.0", Revision: 1}))

		out, err := runOcto(deployDir, "", "-o", "podman", "octo", "init", "--yes")
		require.NoError(t, err)
		require.Contains(t, out, "initialized target default@podman in "+deployDir)

		demoVer, err := shared.ReadTargetVersion(deployDir, "default@podman", "example.com/team/charts", "apps/demo")
		require.NoError(t, err)
		require.Equal(t, "v1.0.0/r2", demoVer.String())
		secondVer, err := shared.ReadTargetVersion(deployDir, "default@podman", "example.com/team/charts", "apps/second")
		require.NoError(t, err)
		require.Equal(t, "v1.1.0/r1", secondVer.String())
		unchanged(t, deployDir)
	})

	t.Run("combined target and operator flags", func(t *testing.T) {
		deployDir := newDeployment(t)
		for _, args := range [][]string{
			{"-t", "staging@docker", "-o", "docker", "octo", "init"},
			{"-t", "staging", "-o", "docker", "octo", "init"},
		} {
			_, err := runOcto(deployDir, "", args...)
			require.Error(t, err)
			require.Contains(t, err.Error(), "cannot combine --target and --operator")
		}
		unchanged(t, deployDir)
	})

	t.Run("unknown or malformed operator", func(t *testing.T) {
		deployDir := newDeployment(t)
		_, err := runOcto(deployDir, "", "-o", "bogus", "octo", "init", "--yes")
		require.ErrorIs(t, err, octo.ErrUnknownOperator)

		for _, target := range []string{"@docker", "prod@"} {
			_, err := runOcto(deployDir, "", "-t", target, "octo", "init", "--yes")
			require.Error(t, err)
			require.Contains(t, err.Error(), "invalid target")
		}
		unchanged(t, deployDir)
	})

	t.Run("chart-only flags", func(t *testing.T) {
		deployDir := newDeployment(t)
		for _, args := range [][]string{
			{"octo", "init", "--format", "yaml"},
			{"octo", "init", "--ext", "x"},
			{"octo", "init", "--cache-dir", "d"},
		} {
			_, err := runOcto(deployDir, "", args...)
			require.Error(t, err)
			require.Contains(t, err.Error(), "require <chart-ref>")
		}
		unchanged(t, deployDir)
	})
}

func TestStandaloneInitChart(t *testing.T) {
	testutil.GitIdentity(t)

	base := t.TempDir()
	chartRoot := filepath.Join(base, "mychart")
	verDir := filepath.Join(chartRoot, "v1.0.0", "r1")

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(base, []string{"octo", "chart", "init", "--module", "example.com/alice/mychart", verDir})
	eng.GlobalConfigPath = ""
	eng.Out = &out
	eng.Err = &errBuf

	require.NoError(t, run(context.Background(), eng))
	require.Contains(t, out.String(), "initialized chart mychart (v1.0.0/r1)")
	require.FileExists(t, filepath.Join(chartRoot, "cue.mod", "module.cue"))
	require.DirExists(t, filepath.Join(chartRoot, "signing"))
	require.FileExists(t, filepath.Join(verDir, "chart.cue"))
	require.FileExists(t, filepath.Join(verDir, "examples", "default", "values.yaml"))
	require.NoDirExists(t, filepath.Join(chartRoot, "library"))
	require.NoDirExists(t, filepath.Join(chartRoot, "apps"))
}

func TestOctoInitAddChartToExistingDeployment(t *testing.T) {
	testutil.GitIdentity(t)
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")

	repoDir, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      example.com/team/charts: "+repoDir+"\n"), 0o600))
	cacheDir := t.TempDir()

	deployDir := filepath.Join(t.TempDir(), "stack")
	runOcto := func(stdin string, args ...string) (string, error) {
		var out bytes.Buffer
		eng := octo.NewEngine(deployDir, args)
		eng.GlobalConfigPath = globalCfg
		eng.In = strings.NewReader(stdin)
		eng.Out = &out
		eng.Err = &bytes.Buffer{}
		err := run(context.Background(), eng)
		return out.String(), err
	}

	// Base deployment from apps/demo.
	_, err := runOcto("stack\nhttps://demo.example.com\n",
		"octo", "init", "--yes", "--format", "yaml", "--cache-dir", cacheDir,
		"-o", "incus", "example.com/team/charts/apps/demo@v1.0.0/r2", deployDir)
	require.NoError(t, err)

	composeBefore, err := os.ReadFile(filepath.Join(deployDir, "compose.yaml"))
	require.NoError(t, err)

	// A second init with a chart ref appends one charts: entry and pins it.
	out, err := runOcto("", "octo", "init", "--yes", "--cache-dir", cacheDir,
		"-o", "incus", "example.com/team/charts/apps/second@v1.1.0/r1")
	require.NoError(t, err)
	require.Contains(t, out, "added chart example.com/team/charts/apps/second to "+deployDir+" (target: default@incus)")

	composeAfter, err := os.ReadFile(filepath.Join(deployDir, "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(composeAfter), "    - chart: example.com/team/charts/apps/demo")
	require.Contains(t, string(composeAfter), "    - chart: example.com/team/charts/apps/second")
	// The original entry and its values survive the text insertion.
	require.Contains(t, string(composeAfter), "public_uri: \"https://demo.example.com\"")

	ver, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/second")
	require.NoError(t, err)
	require.Equal(t, "v1.1.0/r1", ver.String())
	demoVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r2", demoVer.String())

	// The extended deployment validates and renders both charts.
	t.Setenv("XDG_CACHE_HOME", cacheDir)
	out, err = runOcto("", "octo", "config", "validate", "-t", "default@incus")
	require.NoError(t, err)
	require.Contains(t, out, "valid (default@incus")
	out, err = runOcto("", "octo", "config", "show", "-t", "default@incus")
	require.NoError(t, err)
	require.Contains(t, out, "second_web:")
	require.Contains(t, out, "web:")
	_ = composeBefore

	// compose.cue deployments are refused.
	cueDir := filepath.Join(t.TempDir(), "cuestack")
	require.NoError(t, os.MkdirAll(cueDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cueDir, "compose.cue"), []byte("package stack\nname: \"cuestack\"\n\"x-octocompose\": charts: [{chart: \"example.com/team/charts/apps/demo\"}]\n"), 0o600))
	var cueOut bytes.Buffer
	cueEng := octo.NewEngine(cueDir, []string{"octo", "init", "--yes", "--cache-dir", cacheDir, "example.com/team/charts/apps/second"})
	cueEng.GlobalConfigPath = globalCfg
	cueEng.In = strings.NewReader("")
	cueEng.Out = &cueOut
	cueEng.Err = &bytes.Buffer{}
	err = run(context.Background(), cueEng)
	require.Error(t, err)
	require.Contains(t, err.Error(), "compose.cue")
}

func TestOctoInitValuesFile(t *testing.T) {
	testutil.GitIdentity(t)
	workDir := t.TempDir()
	chartDir := filepath.Join(workDir, "charts", "demo", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(chartDir, 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(workDir, "charts", "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "charts", "cue.mod", "module.cue"),
		[]byte("module: \"example.com/demo/charts\"\nlanguage: {\n\tversion: \"v0.18.0\"\n}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"),
		[]byte("package demo\n\nmeta: {\n\tname: \"demo\"\n\tappVersion: \"1.0.0\"\n}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "config.cue"),
		[]byte("package demo\n\nvalues: {\n\tport: *8080 | int & >0 & <=65535\n}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "services.cue"),
		[]byte("package demo\n\nservices: app: {\n\timage: *\"docker.io/library/nginx:1.27\" | string\n\tports: [\"\\(values.port):80\"]\n}\n"), 0o600))

	runInit := func(stdin string, args ...string) (string, error) {
		var out bytes.Buffer
		eng := octo.NewEngine(workDir, append([]string{"octo", "init"}, args...))
		eng.GlobalConfigPath = ""
		eng.In = strings.NewReader(stdin)
		eng.Out = &out
		eng.Err = &bytes.Buffer{}
		err := run(context.Background(), eng)
		return out.String(), err
	}

	chartRef := "./charts/demo/v1.0.0/r1"

	// 1. A YAML values file replaces the value prompts.
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "vals.yaml"), []byte("port: 9090\n"), 0o600))
	deployDir := filepath.Join(workDir, "d1")
	out, err := runInit("demo-app\n", "--yes", "--format", "yaml", "-o", "podman", "--values", "vals.yaml", chartRef, deployDir)
	require.NoError(t, err)
	require.Contains(t, out, "initialized deployment")
	composeBytes, err := os.ReadFile(filepath.Join(deployDir, "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(composeBytes), "      values:\n        port: 9090\n")

	// 2. A CUE values file works with --format cue.
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "vals.cue"), []byte("port: 9091\n"), 0o600))
	cueDir := filepath.Join(workDir, "d2")
	_, err = runInit("demo-app\n", "--yes", "--format", "cue", "-o", "podman", "--values", "vals.cue", chartRef, cueDir)
	require.NoError(t, err)
	cueBytes, err := os.ReadFile(filepath.Join(cueDir, "compose.cue"))
	require.NoError(t, err)
	require.Contains(t, string(cueBytes), "port: 9091")

	// 3. Invalid values fail before the compose file is written.
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "bad.yaml"), []byte("port: 999999\n"), 0o600))
	badDir := filepath.Join(workDir, "d3")
	_, err = runInit("demo-app\n", "--yes", "--format", "yaml", "-o", "podman", "--values", "bad.yaml", chartRef, badDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid values file")
	require.NoFileExists(t, filepath.Join(badDir, "compose.yaml"))

	// 4. --values without <chart-ref> (target-only init) is rejected.
	_, err = runInit("", "--values", "vals.yaml")
	require.Error(t, err)
	require.Contains(t, err.Error(), "require <chart-ref>")
}

func TestVendorOctoDirLifecycle(t *testing.T) {
	testutil.GitIdentity(t)
	keysDir := t.TempDir()
	privPath, pubLine := testutil.GenSSHKeyPair(t, keysDir, "maint")

	ageID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", ageID.Recipient().String())
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")

	base := t.TempDir()
	bareOrigin := filepath.Join(base, "origin.git")
	repoDir := filepath.Join(base, "app")
	require.NoError(t, os.MkdirAll(bareOrigin, 0o750))
	testutil.RunGit(t, bareOrigin, "init", "--bare", "-b", "main")
	require.NoError(t, os.MkdirAll(repoDir, 0o750))
	testutil.RunGit(t, repoDir, "init", "-b", "main")
	testutil.RunGit(t, repoDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, repoDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, repoDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, repoDir, "config", "user.signingkey", privPath)
	testutil.RunGit(t, repoDir, "remote", "add", "origin", bareOrigin)
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# vendor app\n"), 0o600))

	runOcto := func(cwd string, args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, append([]string{"octo"}, args...))
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), err
	}

	// 1. Scaffold the vendor module root under octo/; the git root stays untouched.
	out, err := runOcto(repoDir, "chart", "init", "--vendor", "--module", "example.com/vendor/app/octo", repoDir)
	require.NoError(t, err)
	require.Contains(t, out, "initialized chart app (v1.0.0/r1)")
	octoDir := filepath.Join(repoDir, "octo")
	modBytes, err := os.ReadFile(filepath.Join(octoDir, "cue.mod", "module.cue"))
	require.NoError(t, err)
	require.Contains(t, string(modBytes), "example.com/vendor/app/octo")
	require.FileExists(t, filepath.Join(octoDir, "v1.0.0", "r1", "chart.cue"))
	require.FileExists(t, filepath.Join(repoDir, "README.md"))

	// 2. Commit module root + signers (not the chart version), push to origin.
	testutil.WriteSigningKey(t, octoDir, "maintainer", pubLine)
	testutil.RunGit(t, repoDir, "add", "README.md", "octo/cue.mod", "octo/signing")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "chore: bootstrap vendor repo")
	testutil.RunGit(t, repoDir, "push", "-u", "origin", "main")

	// 3. Push the first version: dry-run reports the git-root-relative path.
	v1r1 := filepath.Join(octoDir, "v1.0.0", "r1")
	out, err = runOcto(repoDir, "chart", "push", "--dry-run", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "dry-run ok: octo/v1.0.0/r1")

	out, err = runOcto(repoDir, "chart", "push", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "pushed octo/octo/v1.0.0/r1")

	// 4. Re-push before merge updates the publish branch; once the version is
	// on the default branch, re-push is rejected as immutable.
	_, err = runOcto(repoDir, "chart", "push", v1r1)
	require.NoError(t, err)
	testutil.RunGit(t, bareOrigin, "update-ref", "refs/heads/main", "refs/heads/octo/octo/v1.0.0/r1")
	_, err = runOcto(repoDir, "chart", "push", v1r1)
	require.ErrorIs(t, err, publish.ErrAlreadyPublished)

	// 5. A new version validates and pushes under octo/v1.1.0/r1.
	_, err = runOcto(repoDir, "chart", "version", v1r1, "v1.1.0/r1")
	require.NoError(t, err)
	v110r1 := filepath.Join(octoDir, "v1.1.0", "r1")
	out, err = runOcto(repoDir, "chart", "push", "--dry-run", v110r1)
	require.NoError(t, err)
	require.Contains(t, out, "dry-run ok: octo/v1.1.0/r1")
	out, err = runOcto(repoDir, "chart", "push", v110r1)
	require.NoError(t, err)
	require.Contains(t, out, "pushed octo/octo/v1.1.0/r1")

	// Simulate both PRs being merged so the consumer side sees the versions.
	testutil.RunGit(t, bareOrigin, "update-ref", "refs/heads/main", "refs/heads/octo/octo/v1.1.0/r1")

	// 6. Module path must match <host>/<owner>/<repo>/octo for vendor layouts;
	//    a mismatch fails fast, before any fetch, even on --dry-run.
	badDir := filepath.Join(base, "badapp")
	require.NoError(t, os.MkdirAll(badDir, 0o750))
	testutil.RunGit(t, badDir, "init", "-b", "main")
	testutil.RunGit(t, badDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, badDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, badDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, badDir, "config", "user.signingkey", privPath)
	testutil.RunGit(t, badDir, "remote", "add", "origin", "git@github.com:vendor/app.git")
	_, err = runOcto(badDir, "chart", "init", "--vendor", "--module", "example.com/wrong/octo", badDir)
	require.NoError(t, err)
	_, err = runOcto(badDir, "chart", "push", "--dry-run", filepath.Join(badDir, "octo", "v1.0.0", "r1"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "module path")

	// 7. Consumer side: a bare ref resolves into the octo/ namespace.
	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      example.com/vendor/app: "+bareOrigin+"\n"), 0o600))

	cacheDir := t.TempDir()
	deployDir := filepath.Join(t.TempDir(), "my-app")
	answers := strings.Join([]string{"y", "yaml", "my-app", "incus", "prod-host"}, "\n") + "\n"

	var outBuf, errBuf bytes.Buffer
	eng := octo.NewEngine(t.TempDir(), []string{
		"octo", "init", "--cache-dir", cacheDir,
		"example.com/vendor/app@v1.1.0", deployDir,
	})
	eng.GlobalConfigPath = globalCfg
	eng.In = strings.NewReader(answers)
	eng.Out = &outBuf
	eng.Err = &errBuf
	require.NoError(t, run(context.Background(), eng), errBuf.String())

	pin, err := shared.ReadSourcePin(deployDir, "example.com/vendor/app")
	require.NoError(t, err)
	require.NotEmpty(t, pin.Revision)
	require.Len(t, pin.SignersHash, 40)

	pinnedVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/vendor/app", "octo")
	require.NoError(t, err)
	require.Equal(t, "v1.1.0/r1", pinnedVer.String())

	composeBytes, err := os.ReadFile(filepath.Join(deployDir, "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(composeBytes), "- chart: example.com/vendor/app/octo")

	pin, pinErr := shared.ReadSourcePin(deployDir, "example.com/vendor/app")
	require.NoError(t, pinErr)
	require.NotEmpty(t, pin.SignersHash)
}
