package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/testutil"
)

// setupGatedChart writes a local chart with an extension and a secret that
// only exists with values.tls, and isolates the age and git setup.
func setupGatedChart(t *testing.T) (workDir string) {
	t.Helper()
	testutil.GitIdentity(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, name := range []string{"OCTOCOMPOSE_AGE_RECIPIENTS", "OCTOCOMPOSE_AGE_KEY", "OCTOCOMPOSE_AGE_KEY_FILE", "OCTOCOMPOSE_TARGET", "OCTOCOMPOSE_OPERATOR", "INCUS_REMOTE"} {
		t.Setenv(name, "")
	}

	workDir = t.TempDir()
	write := func(rel string, body string) {
		path := filepath.Join(workDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	write("charts/cue.mod/module.cue", "module: \"example.com/sec/charts\"\nlanguage: version: \"v0.18.0\"\n")
	write("charts/gated/v1.0.0/r1/chart.cue", `package gated

meta: {name: "gated", appVersion: "1.0.0"}

values: tls: *false | bool

if values.tls {
	secrets: cert_key: {
		file: *"./octocompose/secrets/cert_key" | string
		"x-octocompose": generate: "urlsafe:32"
	}
}

services: gated: image: *"docker.io/library/nginx:1.27" | string
`)
	write("charts/gated/v1.0.0/r1/extensions/extra/extra.cue", "package gated\n\nservices: extra: image: \"docker.io/library/nginx:1.27\"\n")
	write("values.yaml", "tls: true\n")

	return workDir
}

func TestInitCreatesSecretsGatedOnValues(t *testing.T) {
	workDir := setupGatedChart(t)
	_, err := runOctoCmd(t, workDir, "", "init", "--yes", "--format", "yaml", "-o", "docker", "--values", "values.yaml", "./charts/gated/v1.0.0/r1", "123")
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(workDir, "123", "octocompose", "secrets", "cert_key.age"))

	// The project name comes from the directory and stays a string.
	data, err := os.ReadFile(filepath.Join(workDir, "123", "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(data), "name: \"123\"\n")
}

func TestInitAddChartAppliesValuesExtensionsAndSecrets(t *testing.T) {
	workDir := setupGatedChart(t)
	deployDir := filepath.Join(workDir, "stack")
	require.NoError(t, os.MkdirAll(filepath.Join(deployDir, "octocompose", "secrets"), 0o750))
	compose := "name: stack\nx-octocompose:\n  charts:\nservices:\n  web:\n    image: nginx\n"
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(compose), 0o600))
	testutil.DeploymentRepo(t, deployDir)

	args := []string{"init", "--yes", "-o", "docker", "--ext", "extra", "--values", "values.yaml", "./charts/gated/v1.0.0/r1", deployDir}
	_, err := runOctoCmd(t, workDir, "", append(args, "--dry-run")...)
	require.NoError(t, err)
	require.Empty(t, testutil.RunGit(t, deployDir, "status", "--porcelain"))

	_, err = runOctoCmd(t, workDir, "", args...)
	require.NoError(t, err)
	require.Empty(t, testutil.RunGit(t, deployDir, "status", "--porcelain"))
	require.Contains(t, testutil.RunGit(t, deployDir, "show", "--name-only", "--format=", "HEAD"), "octocompose/secrets/cert_key.age")
	out, err := runOctoCmd(t, deployDir, "", "config", "show", "-o", "docker")
	require.NoError(t, err)
	require.Contains(t, out, "gated:")
	require.Contains(t, out, "extra:")
	require.Contains(t, out, "cert_key")
}

func TestInitAddChartPinsEveryTarget(t *testing.T) {
	remote, _, _ := setupSignedChartsRemote(t)
	commitChartVersion(t, remote, "apps", "second", "v1.0.0", "r1", "1.0.0")
	testutil.RunGit(t, remote, "add", "-A")
	testutil.RunGit(t, remote, "commit", "-S", "-m", "second")
	deployDir, cacheDir, globalCfg := setupPullDeployment(t, remote, testutil.RunGit(t, remote, "rev-parse", "HEAD"))
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"),
		[]byte("name: d\nx-octocompose:\n  charts:\n    - chart: "+testChartsRepo+"/apps/demo\n"), 0o600))
	require.NoError(t, shared.WriteTargetVersion(deployDir, "staging@docker", testChartsRepo, "apps/demo", shared.Version{Semver: "v1.0.0", Revision: 1}))
	testutil.RunGit(t, deployDir, "add", "-A")
	testutil.RunGit(t, deployDir, "commit", "-S", "-m", "compose")

	_, err := runOctoCmd(t, deployDir, globalCfg, "init", "--yes", "-o", "docker", "--cache-dir", cacheDir, testChartsRepo+"/apps/second", deployDir)
	require.NoError(t, err)
	for _, target := range []string{"default@docker", "default@incus", "staging@docker"} {
		version, err := shared.ReadTargetVersion(deployDir, target, testChartsRepo, "apps/second")
		require.NoError(t, err, target)
		require.Equal(t, "v1.0.0/r1", version.String())
	}
	require.Empty(t, testutil.RunGit(t, deployDir, "status", "--porcelain"))
}

func TestChartInitWithDigitName(t *testing.T) {
	testutil.GitIdentity(t)
	repoDir := filepath.Join(t.TempDir(), "charts")
	_, err := runOctoCmd(t, t.TempDir(), "", "chart", "init", "--repo", repoDir)
	require.NoError(t, err)
	version := filepath.Join(repoDir, "apps", "2fauth", "v1.0.0", "r1")
	_, err = runOctoCmd(t, repoDir, "", "chart", "init", version)
	require.NoError(t, err)
	_, err = runOctoCmd(t, repoDir, "", "verify", "--dir", ".")
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(version, "chart.cue"))
	require.NoError(t, err)
	require.Contains(t, string(data), `"2fauth"`)
}

func TestVerifyRepoValidatesVendorCharts(t *testing.T) {
	repoDir, _, _ := testutil.SignedVendorRepo(t, "vendor-repo")
	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      github.com/acme/app: "+repoDir+"\n"), 0o600))
	verify := func() (string, error) {
		_, errOut, err := runOctoPlain(t, t.TempDir(), globalCfg, "verify", "--progress", "plain", "--repo", "github.com/acme/app", "--cache-dir", t.TempDir())
		return errOut, err
	}
	out, err := verify()
	require.NoError(t, err)
	require.Contains(t, out, "charts 2 valid")
}
