package main

import (
	"bytes"
	"context"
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

// writeChartLifecycle gives one demo chart version a pre-upgrade and a
// post-upgrade step.
func writeChartLifecycle(t *testing.T, repoDir string, ver string, prepareCommand string) {
	t.Helper()

	dir := filepath.Join(repoDir, "apps", "demo", filepath.FromSlash(ver))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "lifecycle.cue"), []byte(`package demo

lifecycle: {
	steps: {
		prepare: {
			image:   "docker.io/library/busybox:1.36"
			volumes: []
			command: ["sh", "-c", "`+prepareCommand+`"]
		}
		migrate: {
			image:   "docker.io/library/busybox:1.36"
			volumes: []
			command: ["sh", "-c", "migrate"]
		}
	}
	run: {
		"pre-upgrade":  ["prepare"]
		"post-upgrade": ["migrate"]
	}
}
`), 0o600))
}

// upgradeFixture is a deployment pinned to v1.0.0/r1 of a signed demo chart repo
// that also publishes v1.1.0/r1, with a fake engine logging every invocation.
type upgradeFixture struct {
	deployDir string
	callLog   string
}

// newUpgradeFixture builds the fixture; the v1.1.0 chart's prepare step runs
// prepareCommand, and the fake engine fails the service named in failService.
func newUpgradeFixture(t *testing.T, prepareCommand string, failService string) upgradeFixture {
	t.Helper()

	keysDir := t.TempDir()
	priv, pub := testutil.GenSSHKeyPair(t, keysDir, "maint")

	repoDir := t.TempDir()
	testutil.RunGit(t, repoDir, "init", "-b", "main")
	testutil.RunGit(t, repoDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, repoDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, repoDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, repoDir, "config", "user.signingkey", priv)
	require.NoError(t, os.MkdirAll(filepath.Join(repoDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "cue.mod", "module.cue"),
		[]byte("module: \"github.com/octocompose/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "maint/key1.pub", pub))

	writeDemoChartVersion(t, repoDir, "v1.0.0/r1", "1.0.0", "", "")
	writeChartLifecycle(t, repoDir, "v1.0.0/r1", "prepare")
	testutil.RunGit(t, repoDir, "add", "-A")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "v1.0.0/r1")
	rev1 := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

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
        github.com/octocompose/charts: `+repoDir+`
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
	require.NoError(t, trust.WriteSigner(trust.SignersDir(deployDir, "github.com/octocompose/charts"), "maint/key1.pub", pub))

	writeDemoChartVersion(t, repoDir, "v1.1.0/r1", "1.1.0", "", "")
	writeChartLifecycle(t, repoDir, "v1.1.0/r1", prepareCommand)
	testutil.RunGit(t, repoDir, "add", "-A")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "v1.1.0/r1")

	binDir := t.TempDir()
	callLog := filepath.Join(deployDir, "engine.log")
	script := `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
printf '%s\n' "$*" >> "` + callLog + `"
`
	if failService != "" {
		script += `case "$*" in
  *"run --rm ` + failService + `"*) exit 9 ;;
esac
`
	}

	writeFakeBin(t, binDir, "incus-compose", script)

	path, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+path)
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	return upgradeFixture{deployDir: deployDir, callLog: callLog}
}

// upgrade runs `octo upgrade` in the fixture's deployment with the given cache
// dir and flags, returning what the command printed.
func (f upgradeFixture) upgrade(t *testing.T, cacheDir string, args ...string) (string, error) {
	t.Helper()

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(f.deployDir, append([]string{"octo", "upgrade", "--cache-dir", cacheDir}, args...))
	eng.GlobalConfigPath = ""
	eng.Out = &out
	eng.Err = &errBuf

	err := run(context.Background(), eng)

	return out.String(), err
}

func TestOctoUpgradeRunsLifecyclePhasesAroundTheSwap(t *testing.T) {
	f := newUpgradeFixture(t, "prepare", "")
	cacheDir := t.TempDir()

	// A dry run names the phases it would run and execs nothing.
	out, err := f.upgrade(t, cacheDir, "--dry-run")
	require.NoError(t, err)
	require.Contains(t, out, "upgrade plan (default@incus): v1.0.0/r1 -> v1.1.0/r1\n")
	require.Contains(t, out, "phase pre-upgrade: demo/prepare\n")
	require.Contains(t, out, "phase post-upgrade: demo/migrate\n")
	require.NoFileExists(t, f.callLog)

	_, err = f.upgrade(t, cacheDir)
	require.NoError(t, err)

	logBytes, err := os.ReadFile(f.callLog)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	require.Len(t, lines, 4, "pre-upgrade, backup create, up, post-upgrade: %v", lines)

	// pre-upgrade runs from the staged build - the version being deployed -
	// backup create runs before up, and post-upgrade from the build the swap left live.
	stagedDir := filepath.Join(f.deployDir, "builds", "default@incus.new")
	liveDir := filepath.Join(f.deployDir, "builds", "default@incus")
	require.Contains(t, lines[0], "-f "+filepath.Join(stagedDir, "demo-stack", "compose.yaml"))
	require.Contains(t, lines[0], "-f "+filepath.Join(stagedDir, "octo_phases", "pre-upgrade.yaml")+" --os-env run --rm pre-upgrade-1")
	require.Contains(t, lines[1], "backup create --name default@incus-")
	require.Contains(t, lines[2], "up -d --remove-orphans")
	require.Contains(t, lines[3], "-f "+filepath.Join(liveDir, "octo_phases", "post-upgrade.yaml")+" --os-env run --rm post-upgrade-1")

	// The swapped build keeps both phase files, and neither reaches compose.yaml.
	require.FileExists(t, filepath.Join(liveDir, "octo_phases", "pre-upgrade.yaml"))
	require.FileExists(t, filepath.Join(liveDir, "octo_phases", "post-upgrade.yaml"))

	composeYAML, err := os.ReadFile(filepath.Join(liveDir, "demo-stack", "compose.yaml"))
	require.NoError(t, err)
	require.NotContains(t, string(composeYAML), "pre-upgrade-1")
	require.NotContains(t, string(composeYAML), "busybox")
}

func TestOctoUpgradeAbortsOnAFailedPreUpgradeStep(t *testing.T) {
	f := newUpgradeFixture(t, "prepare", "pre-upgrade-1")
	cacheDir := t.TempDir()

	_, err := f.upgrade(t, cacheDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "pre-upgrade for v1.1.0/r1 failed")
	require.Contains(t, err.Error(), "pre-upgrade step demo/prepare")

	// Nothing was deployed and the version pin is still the old one; the whole
	// engine log is the failed step.
	logBytes, err := os.ReadFile(f.callLog)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	require.Len(t, lines, 1, "only the failed step reached the engine: %v", lines)
	require.Contains(t, lines[0], "run --rm pre-upgrade-1")

	gotVer, err := git.ReadTargetVersion(f.deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", gotVer.String())
}
