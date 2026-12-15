package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/testutil"
	"github.com/octocompose/octoctl/internal/trust"
)

func setupMessageChartDeployment(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	chartDir := filepath.Join(root, "chart")
	require.NoError(t, os.MkdirAll(filepath.Join(chartDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "cue.mod", "module.cue"),
		[]byte("module: \"example.com/msgchart\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"), []byte(`package msgchart
meta: name: "msgchart"
values: prefix: *"dns-" | string
"x-octocompose": {
	warnings: ["Disable \"Allow user sign up\" right after creating your user."]
	deprecations: ["old option will be removed"]
	info: ["Point your clients' DNS at \(values.prefix)dnscrypt-proxy."]
}
services: web: image: "docker.io/library/nginx:1.27"
`), 0o600))

	deployDir := filepath.Join(root, "deploy")
	require.NoError(t, os.MkdirAll(deployDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: msg-stack
x-octocompose:
  charts:
    - chart: `+chartDir+`
      values:
        prefix: prod-
`), 0o600))

	return deployDir
}

func TestConfigCommandsSurfaceMessages(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	cwd := setupMessageChartDeployment(t)

	runSplit := func(args ...string) (string, string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, args)
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), errBuf.String(), err
	}

	// config validate (human): all three kinds on stdout after verdict.
	out, errOut, err := runSplit("octo", "config", "validate", "-t", "default@incus")
	require.NoError(t, err)
	require.Empty(t, errOut)
	require.Equal(t, strings.Join([]string{
		"valid (default@incus, project: msg-stack)",
		`warning: Disable "Allow user sign up" right after creating your user.`,
		"deprecated: old option will be removed",
		"info: Point your clients' DNS at prod-dnscrypt-proxy.",
		"",
	}, "\n"), out)

	// config validate --json: valid JSON with warnings, deprecations, info arrays and no human lines.
	out, errOut, err = runSplit("octo", "config", "validate", "-t", "default@incus", "--json")
	require.NoError(t, err)
	require.Empty(t, errOut)
	var payload struct {
		Valid        bool     `json:"valid"`
		Target       string   `json:"target"`
		Project      string   `json:"project"`
		Warnings     []string `json:"warnings"`
		Deprecations []string `json:"deprecations"`
		Info         []string `json:"info"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &payload))
	require.True(t, payload.Valid)
	require.Equal(t, []string{`Disable "Allow user sign up" right after creating your user.`}, payload.Warnings)
	require.Equal(t, []string{"old option will be removed"}, payload.Deprecations)
	require.Equal(t, []string{"Point your clients' DNS at prod-dnscrypt-proxy."}, payload.Info)

	// config show: stdout stays pure compose YAML; stderr carries the messages header.
	out, errOut, err = runSplit("octo", "config", "show", "-t", "default@incus")
	require.NoError(t, err)
	require.Contains(t, out, "name: msg-stack")
	require.NotContains(t, out, "warning:")
	require.NotContains(t, out, "deprecated:")
	require.NotContains(t, out, "info:")
	require.Equal(t, strings.Join([]string{
		`warning: Disable "Allow user sign up" right after creating your user.`,
		"deprecated: old option will be removed",
		"info: Point your clients' DNS at prod-dnscrypt-proxy.",
		"",
	}, "\n"), errOut)

	// config diff: messages on stderr, diff on stdout.
	out, errOut, err = runSplit("octo", "config", "diff", "-t", "default@incus")
	require.NoError(t, err)
	require.Contains(t, out, "+name: msg-stack")
	require.NotContains(t, out, "warning:")
	require.Contains(t, errOut, "warning: Disable")
	require.Contains(t, errOut, "deprecated: old option will be removed")
	require.Contains(t, errOut, "info: Point your clients' DNS at prod-dnscrypt-proxy.")
}

func TestPassThroughUpMessageOrderingAndFailure(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	cwd := setupMessageChartDeployment(t)
	binDir := t.TempDir()
	failFile := filepath.Join(cwd, "fail-engine")

	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
echo "engine-running:$*"
if [ -f "`+failFile+`" ]; then exit 2; fi
`)
	t.Setenv("PATH", binDir)

	runCombined := func(args ...string) (string, error) {
		var combined bytes.Buffer
		eng := octo.NewEngine(cwd, args)
		eng.GlobalConfigPath = ""
		eng.Out = &combined
		eng.Err = &combined
		err := run(context.Background(), eng)
		return combined.String(), err
	}

	// up -d: warnings and deprecations BEFORE engine output, info AFTER engine output.
	combined, err := runCombined("-t", "default@incus", "up", "-d")
	require.NoError(t, err)
	warnIdx := strings.Index(combined, "warning: Disable")
	depIdx := strings.Index(combined, "deprecated: old option will be removed")
	engIdx := strings.Index(combined, "engine-running:")
	infoIdx := strings.Index(combined, "info: Point your clients' DNS at prod-dnscrypt-proxy.")
	require.Greater(t, warnIdx, -1)
	require.Greater(t, depIdx, warnIdx)
	require.Greater(t, engIdx, depIdx)
	require.Greater(t, infoIdx, engIdx)

	// ClassRender (build): warnings + deprecations print, info does NOT.
	combined, err = runCombined("-t", "default@incus", "build")
	require.NoError(t, err)
	require.Contains(t, combined, "warning: Disable")
	require.Contains(t, combined, "deprecated: old option will be removed")
	require.NotContains(t, combined, "info:")

	// ClassRuntime (ps): reuses build on disk, stays quiet.
	combined, err = runCombined("-t", "default@incus", "ps")
	require.NoError(t, err)
	require.NotContains(t, combined, "warning:")
	require.NotContains(t, combined, "deprecated:")
	require.NotContains(t, combined, "info:")

	// Failing up: warnings + deprecations print before failure; info is ABSENT.
	require.NoError(t, os.WriteFile(failFile, []byte("1"), 0o600))
	combined, err = runCombined("-t", "default@incus", "up", "-d")
	require.Error(t, err)
	require.Contains(t, combined, "warning: Disable")
	require.Contains(t, combined, "deprecated: old option will be removed")
	require.NotContains(t, combined, "info:")
}

func TestOctoUpgradeSurfacesStepMessages(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	keysDir := t.TempDir()
	alicePriv, alicePub := testutil.GenSSHKeyPair(t, keysDir, "alice")

	mirrorDir := t.TempDir()
	testutil.RunGit(t, mirrorDir, "init", "-b", "main")
	testutil.RunGit(t, mirrorDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, mirrorDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, mirrorDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, mirrorDir, "config", "user.signingkey", alicePriv)

	require.NoError(t, os.MkdirAll(filepath.Join(mirrorDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, "cue.mod", "module.cue"),
		[]byte("module: \"github.com/octocompose/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	require.NoError(t, trust.WriteSigner(filepath.Join(mirrorDir, "signers"), "alice/key1.pub", alicePub))

	writeDemoChartVersion(t, mirrorDir, "v1.0.0/r1", "1.0.0", "", "")
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v1.0.0/r1")
	rev1 := testutil.RunGit(t, mirrorDir, "rev-parse", "HEAD")

	writeDemoChartVersion(t, mirrorDir, "v1.1.0/r1", "1.1.0", "", "")
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, "apps", "demo", "v1.1.0", "r1", "messages.cue"), []byte(`package demo
"x-octocompose": {
	warnings: ["review v1.1.0 settings"]
	deprecations: ["v1.0.0 compat flag removed in v2"]
	info: ["visit https://\(values.host)"]
}
`), 0o600))
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v1.1.0/r1")

	deployDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: demo-stack
x-octocompose:
  charts:
    - chart: github.com/octocompose/charts/apps/demo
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
	require.NoError(t, trust.WriteSigner(trust.SignersDir(deployDir, "github.com/octocompose/charts"), "alice/key1.pub", alicePub))

	binDir := t.TempDir()
	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
exit 0
`)
	t.Setenv("PATH", binDir)

	cacheDir := t.TempDir()
	runUpgrade := func(args ...string) (string, string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(deployDir, args)
		eng.GlobalConfigPath = ""
		eng.CacheDir = cacheDir
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), errBuf.String(), err
	}

	// Dry run prints target step's messages on stdout.
	out, errOut, err := runUpgrade("octo", "upgrade", "-t", "default@incus", "--dry-run")
	require.NoError(t, err)
	require.Empty(t, errOut)
	require.Contains(t, out, "upgrade plan (default@incus): v1.0.0/r1 -> v1.1.0/r1\n")
	require.Contains(t, out, "warning: review v1.1.0 settings\n")
	require.Contains(t, out, "deprecated: v1.0.0 compat flag removed in v2\n")
	require.Contains(t, out, "info: visit https://demo.example.com\n")

	// Live upgrade prints target step's messages on stdout after upgrading the step.
	out, _, err = runUpgrade("octo", "upgrade", "-t", "default@incus", "--no-backup")
	require.NoError(t, err)
	upIdx := strings.Index(out, "upgraded default@incus to v1.1.0/r1\n")
	warnIdx := strings.Index(out, "warning: review v1.1.0 settings\n")
	depIdx := strings.Index(out, "deprecated: v1.0.0 compat flag removed in v2\n")
	infoIdx := strings.Index(out, "info: visit https://demo.example.com\n")
	require.Greater(t, upIdx, -1)
	require.Greater(t, warnIdx, upIdx)
	require.Greater(t, depIdx, warnIdx)
	require.Greater(t, infoIdx, depIdx)
}
