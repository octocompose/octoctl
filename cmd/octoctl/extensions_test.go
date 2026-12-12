package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/testutil"
	"github.com/octocompose/octoctl/internal/trust"
)

func setupExtChart(t *testing.T, chartDir string) {
	t.Helper()

	write := func(rel string, body string) {
		p := filepath.Join(chartDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	}

	write("chart.cue", `package cloud

meta: {
	name:       "cloud"
	appVersion: "1.0.0"
	extensions: {
		collabora: {
			description: "Collabora Online"
			default:     true
		}
		clamav: {
			description: "ClamAV scanner"
		}
		"web/drawio": {
			description: "Draw.io editor"
		}
	}
}
`)
	write("config.cue", `package cloud

values: {
	domain: string
}
`)
	write("services.cue", `package cloud

services: core: {
	image: *"docker.io/library/nginx:1.27" | string
	environment: DOMAIN: values.domain
}
`)
	write("extensions/collabora/collabora.cue", `package cloud

values: collabora: {
	domain: string
}

secrets: collabora_key: {
	file: *"./octocompose/secrets/collabora_key" | string
	"x-octocompose": generate: "hex:16"
}

services: collabora: {
	image: *"docker.io/collabora/code:24.04" | string
	secrets: ["collabora_key"]
	environment: DOMAIN: values.collabora.domain
}
`)
	write("extensions/clamav/clamav.cue", `package cloud

values: clamav: {
	mirror: string
}

secrets: clamav_key: {
	file: *"./octocompose/secrets/clamav_key" | string
	"x-octocompose": generate: "hex:16"
}

services: clamav: {
	image: *"docker.io/clamav/clamav:1.4" | string
	secrets: ["clamav_key"]
	environment: MIRROR: values.clamav.mirror
}
`)
	write("extensions/web/drawio/drawio.cue", `package cloud

services: drawio: {
	image: *"docker.io/jgraph/drawio:latest" | string
}
`)
}

func TestOctoInitExtensions(t *testing.T) {
	workDir := t.TempDir()
	chartDir := filepath.Join(workDir, "charts", "apps", "cloud", "v1.0.0", "r1")
	setupExtChart(t, chartDir)

	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", id.Recipient().String())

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

	// 1. Interactive prompt lists extensions with (default) and description, only prompts for enabled values/secrets.
	interactiveDir := filepath.Join(workDir, "interactive")
	stdin := strings.Join([]string{
		"yaml",                 // format
		"my-cloud",             // project name
		"podman",               // operator
		"local",                // podman target init
		"collabora,web/drawio", // extensions
		"cloud.example.com",    // values.domain
		"office.example.com",   // values.collabora.domain
	}, "\n") + "\n"

	out, err := runInit(stdin, chartDir, interactiveDir)
	require.NoError(t, err)
	assert.Contains(t, out, "Available extensions:")
	assert.Contains(t, out, "collabora (default): Collabora Online")
	assert.Contains(t, out, "clamav: ClamAV scanner")
	assert.Contains(t, out, "web/drawio: Draw.io editor")

	composeBytes, err := os.ReadFile(filepath.Join(interactiveDir, "compose.yaml"))
	require.NoError(t, err)
	composeYAML := string(composeBytes)
	assert.Contains(t, composeYAML, "extensions:\n        - collabora\n        - web/drawio\n")
	assert.Contains(t, composeYAML, "domain: cloud.example.com")
	assert.Contains(t, composeYAML, "domain: office.example.com")
	assert.NotContains(t, composeYAML, "mirror:")
	require.FileExists(t, filepath.Join(interactiveDir, "octocompose", "secrets", "collabora_key.age"))
	require.NoFileExists(t, filepath.Join(interactiveDir, "octocompose", "secrets", "clamav_key.age"))

	// 2. --yes without --ext selects default: true extensions (collabora) and writes CUE format.
	yesDir := filepath.Join(workDir, "yes-cue")
	yesStdin := strings.Join([]string{
		"my-cloud-cue",       // project name
		"cloud.example.com",  // values.domain
		"office.example.com", // values.collabora.domain
	}, "\n") + "\n"
	_, err = runInit(yesStdin, "--yes", "--format", "cue", "--operator", "podman", chartDir, yesDir)
	require.NoError(t, err)

	cueBytes, err := os.ReadFile(filepath.Join(yesDir, "compose.cue"))
	require.NoError(t, err)
	assert.Contains(t, string(cueBytes), "extensions: [\n\t\t\t\t\"collabora\",\n\t\t\t]")
	require.FileExists(t, filepath.Join(yesDir, "octocompose", "secrets", "collabora_key.age"))
	require.NoFileExists(t, filepath.Join(yesDir, "octocompose", "secrets", "clamav_key.age"))

	// 3. --yes --ext none disables defaults and omits extensions: from compose.yaml.
	noneDir := filepath.Join(workDir, "none-yaml")
	noneStdin := strings.Join([]string{
		"base-cloud",        // project name
		"cloud.example.com", // values.domain
	}, "\n") + "\n"
	_, err = runInit(noneStdin, "--yes", "--format", "yaml", "--operator", "podman", "--ext", "none", chartDir, noneDir)
	require.NoError(t, err)

	noneBytes, err := os.ReadFile(filepath.Join(noneDir, "compose.yaml"))
	require.NoError(t, err)
	assert.NotContains(t, string(noneBytes), "extensions:")
	require.NoFileExists(t, filepath.Join(noneDir, "octocompose", "secrets", "collabora_key.age"))

	// 4. Repeated --ext flags work together.
	repDir := filepath.Join(workDir, "rep-yaml")
	repStdin := strings.Join([]string{
		"rep-cloud",          // project name
		"cloud.example.com",  // values.domain
		"mirror.example.com", // values.clamav.mirror
	}, "\n") + "\n"
	_, err = runInit(repStdin, "--yes", "--format", "yaml", "--operator", "podman", "--ext", "clamav", "--ext", "web/drawio", chartDir, repDir)
	require.NoError(t, err)
	repBytes, err := os.ReadFile(filepath.Join(repDir, "compose.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(repBytes), "extensions:\n        - clamav\n        - web/drawio\n")
	require.FileExists(t, filepath.Join(repDir, "octocompose", "secrets", "clamav_key.age"))
	require.NoFileExists(t, filepath.Join(repDir, "octocompose", "secrets", "collabora_key.age"))

	// 5. Invalid --ext combinations fail loudly.
	errStdin := strings.Join([]string{"err-app"}, "\n") + "\n"
	_, err = runInit(errStdin, "--yes", "--format", "yaml", "--operator", "podman", "--ext", "none,clamav", chartDir, filepath.Join(workDir, "err1"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "none")

	_, err = runInit(errStdin, "--yes", "--format", "yaml", "--operator", "podman", "--ext", "typo", chartDir, filepath.Join(workDir, "err2"))
	require.ErrorIs(t, err, render.ErrUnknownExtension)

	noExtChart := filepath.Join(workDir, "charts", "apps", "plain", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(noExtChart, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(noExtChart, "chart.cue"), []byte("package plain\nmeta: name: \"plain\"\nservices: app: image: \"nginx:1.27\"\n"), 0o600))
	_, err = runInit(errStdin, "--yes", "--format", "yaml", "--operator", "podman", "--ext", "foo", noExtChart, filepath.Join(workDir, "err3"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "defines no extensions")
}

func TestOctoChartPushAndMergeExtensions(t *testing.T) {
	f := setupMergeFixture(t)

	// Add an app with extensions and an example using an extension on a contributor branch.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-ext", "origin/main")
	appDir := filepath.Join(f.contribRepo, "apps", "cloud", "v1.0.0", "r1")
	setupExtChart(t, appDir)
	require.NoError(t, os.MkdirAll(filepath.Join(appDir, "examples", "full"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(appDir, "examples", "full", "compose.yaml"), []byte(`
name: cloud-full
x-octocompose:
  charts:
    - chart: github.com/octocompose/charts/apps/cloud@v1.0.0/r1
      extensions:
        - collabora
        - web/drawio
      values:
        domain: cloud.example.com
        collabora:
          domain: office.example.com
`), 0o600))

	// Valid chart with extensions passes `octo chart push --dry-run` (run from maintRepo with signer).
	maintAppDir := filepath.Join(f.maintRepo, "apps", "cloud", "v1.0.0", "r1")
	setupExtChart(t, maintAppDir)
	require.NoError(t, os.MkdirAll(filepath.Join(maintAppDir, "examples", "full"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(maintAppDir, "examples", "full", "compose.yaml"), []byte(`
name: cloud-full
x-octocompose:
  charts:
    - chart: github.com/octocompose/charts/apps/cloud@v1.0.0/r1
      extensions:
        - collabora
        - web/drawio
      values:
        domain: cloud.example.com
        collabora:
          domain: office.example.com
`), 0o600))

	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "push", "--dry-run", maintAppDir)
	require.NoError(t, err)
	assert.Contains(t, out, "dry-run ok")

	// `octo chart version` copies extensions/ and validates them.
	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "version", maintAppDir, "r2")
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(f.maintRepo, "apps", "cloud", "v1.0.0", "r2", "extensions", "collabora", "collabora.cue"))

	// Broken extension (wrong package name) fails `octo chart push --dry-run`.
	require.NoError(t, os.WriteFile(
		filepath.Join(maintAppDir, "extensions", "web", "drawio", "drawio.cue"),
		[]byte("package wrongpkg\nservices: drawio: image: \"nginx:1.27\"\n"), 0o600))
	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "push", "--dry-run", maintAppDir)
	require.Error(t, err)

	// Restore drawio.cue, then add a dangling meta.extensions entry -> fails `octo chart push --dry-run`.
	setupExtChart(t, maintAppDir)
	require.NoError(t, os.WriteFile(filepath.Join(maintAppDir, "chart.cue"), []byte(`package cloud

meta: {
	name: "cloud"
	extensions: nonexistent: description: "Does not exist"
}
`), 0o600))
	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "push", "--dry-run", maintAppDir)
	require.ErrorIs(t, err, render.ErrUnknownExtension)

	// Clean up untracked files in maintRepo before merge test.
	require.NoError(t, os.RemoveAll(filepath.Join(f.maintRepo, "apps", "cloud")))

	// Valid PR with extensions merges cleanly via `octo chart merge --dry-run`.
	testutil.RunGit(t, f.contribRepo, "add", "apps/cloud")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(cloud): add chart with extensions")
	pushPRBranch(t, f.contribRepo, 70, "pr-ext")

	out, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--dry-run", "70")
	require.NoError(t, err)
	assert.Contains(t, out, "dry-run ok")

	// Merge PR #70 for real, then verify validateAllApps catches a library change breaking an extension.
	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "70")
	require.NoError(t, err)

	// Publish the postgres library package first so apps can import it.
	testutil.RunGit(t, f.contribRepo, "fetch", "origin")
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-pg-lib", "origin/main")
	pgPkgDir := filepath.Join(f.contribRepo, "packages", "library", "postgres")
	require.NoError(t, os.MkdirAll(filepath.Join(pgPkgDir, "v15.8.0", "r1"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(pgPkgDir, "v15.8.0", "r1", "version.cue"),
		[]byte("package ver\n#Service: { image: *\"docker.io/library/postgres:15.8\" | string, ... }\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(pgPkgDir, "package.cue"),
		[]byte("package pkg\n\nimport v15 \"github.com/octocompose/charts/packages/library/postgres/v15.8.0/r1:ver\"\n\ntags: \"v15\": v15.#Service\n"), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "packages/library/postgres")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(postgres): add library package")
	pushPRBranch(t, f.contribRepo, 69, "pr-pg-lib")
	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "69")
	require.NoError(t, err)

	// Add an app whose extension imports the postgres package tag.
	testutil.RunGit(t, f.contribRepo, "fetch", "origin")
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-ext-lib", "origin/main")
	libAppDir := filepath.Join(f.contribRepo, "apps", "libext", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(filepath.Join(libAppDir, "extensions", "db"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(libAppDir, "chart.cue"),
		[]byte("package libext\nmeta: name: \"libext\"\nservices: app: image: \"nginx:1.27\"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(libAppDir, "extensions", "db", "db.cue"),
		[]byte("package libext\nimport pg \"github.com/octocompose/charts/packages/library/postgres:pkg\"\nservices: db: pg.tags.\"v15\" & { restart: \"always\" }\n"), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "apps/libext")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(libext): add extension importing the postgres package")
	pushPRBranch(t, f.contribRepo, 71, "pr-ext-lib")
	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "71")
	require.NoError(t, err)

	// Now submit a PR moving the v15 tag to a new version dir with a conflicting
	// constraint -> validateAllApps catches the broken extension!
	testutil.RunGit(t, f.contribRepo, "fetch", "origin")
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-break-lib", "origin/main")
	require.NoError(t, os.MkdirAll(filepath.Join(pgPkgDir, "v15.9.0", "r1"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(pgPkgDir, "v15.9.0", "r1", "version.cue"),
		[]byte("package ver\n#Service: { image: *\"docker.io/library/postgres:15.9\" | string, restart: \"no\" }\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(pgPkgDir, "package.cue"),
		[]byte("package pkg\n\nimport v159 \"github.com/octocompose/charts/packages/library/postgres/v15.9.0/r1:ver\"\n\ntags: \"v15\": v159.#Service\n"), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "packages/library/postgres")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(postgres): breaking library update")
	pushPRBranch(t, f.contribRepo, 72, "pr-break-lib")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--dry-run", "72")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "validating apps/ after library update")
}

func TestOctoUpgradeAbortsWhenExtensionDropped(t *testing.T) {
	priv, pub := testutil.GenSSHKeyPair(t, t.TempDir(), "alice")

	mirrorDir := t.TempDir()
	testutil.RunGit(t, mirrorDir, "init", "-b", "main")
	testutil.RunGit(t, mirrorDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, mirrorDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, mirrorDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, mirrorDir, "config", "user.signingkey", priv)

	require.NoError(t, os.MkdirAll(filepath.Join(mirrorDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, "cue.mod", "module.cue"),
		[]byte("module: \"github.com/octocompose/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	require.NoError(t, trust.WriteSigner(filepath.Join(mirrorDir, "signers"), "alice/key1.pub", pub))

	// v1.0.0/r1 has extensions/extra/.
	writeDemoChartVersion(t, mirrorDir, "v1.0.0/r1", "1.0.0", "", "")
	extDir := filepath.Join(mirrorDir, "apps", "demo", "v1.0.0", "r1", "extensions", "extra")
	require.NoError(t, os.MkdirAll(extDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(extDir, "extra.cue"),
		[]byte("package demo\nservices: extra: image: \"busybox:1.36\"\n"), 0o600))
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v1.0.0/r1 with extra extension")
	rev1 := testutil.RunGit(t, mirrorDir, "rev-parse", "HEAD")

	// v1.1.0/r1 drops extensions/extra/.
	writeDemoChartVersion(t, mirrorDir, "v1.1.0/r1", "1.1.0", "", "")
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v1.1.0/r1 without extra extension")

	deployDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: demo-stack
x-octocompose:
  charts:
    - chart: github.com/octocompose/charts/apps/demo
      extensions:
        - extra
      values:
        host: demo.example.com
  octoctl:
    repos:
      rewrite:
        github.com/octocompose/charts: `+mirrorDir+`
`), 0o600))
	require.NoError(t, git.WriteSourcePin(deployDir, "github.com/octocompose/charts", git.SourcePin{
		URL:      "https://github.com/octocompose/charts.git",
		Branch:   "main",
		Revision: rev1,
	}))
	require.NoError(t, git.WriteTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo", git.Version{
		Semver:   "v1.0.0",
		Revision: 1,
	}))
	require.NoError(t, trust.WriteSigner(trust.SignersDir(deployDir, "github.com/octocompose/charts"), "alice/key1.pub", pub))

	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(deployDir, []string{"octo", "upgrade", "--cache-dir", t.TempDir()})
	eng.GlobalConfigPath = ""
	eng.Out = &out
	eng.Err = &errBuf

	err := run(context.Background(), eng)
	require.ErrorIs(t, err, render.ErrUnknownExtension)

	// Target version and source pin remain untouched.
	gotVer, err := git.ReadTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", gotVer.String())

	gotPin, err := git.ReadSourcePin(deployDir, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, rev1, gotPin.Revision)
}
