package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/shared"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/testutil"
)

// writeChartLifecycle gives one demo chart version a pre-upgrade and a
// post-upgrade step, optionally gated on the given when lists (empty writes
// ungated steps).
func writeChartLifecycle(t *testing.T, repoDir string, ver string, prepareCommand string, prepareWhen, migrateWhen string) {
	t.Helper()

	whenField := func(when string) string {
		if when == "" {
			return ""
		}
		return "\n\t\t\twhen: " + when
	}

	dir := filepath.Join(repoDir, "apps", "demo", filepath.FromSlash(ver))
	cue := `package demo

lifecycle: {
	steps: {
		prepare: {
			image:   "docker.io/library/busybox:1.36"
			volumes: []
			command: ["sh", "-c", "` + prepareCommand + `"]` + whenField(prepareWhen) + `
		}
		migrate: {
			image:   "docker.io/library/busybox:1.36"
			volumes: []
			command: ["sh", "-c", "migrate"]` + whenField(migrateWhen) + `
		}
	}
	run: {
		"pre-upgrade":  ["prepare"]
		"post-upgrade": ["migrate"]
	}
}
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "lifecycle.cue"), []byte(cue), 0o600))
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
	return newUpgradeFixturePinned(t, "v1.0.0/r1", prepareCommand, failService, "", "")
}

// newUpgradeFixturePinned is newUpgradeFixture with the deployment pinned at
// pinVer and the v1.1.0 chart's steps gated on the given when lists (empty
// writes ungated steps).
func newUpgradeFixturePinned(t *testing.T, pinVer, prepareCommand, failService, prepareWhen, migrateWhen string) upgradeFixture {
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
	testutil.WriteSigningKey(t, repoDir, "maintainer", pub)

	writeDemoChartVersion(t, repoDir, "v1.0.0/r1", "1.0.0", "", "")
	writeChartLifecycle(t, repoDir, "v1.0.0/r1", "prepare", "", "")
	testutil.RunGit(t, repoDir, "add", "-A")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "v1.0.0/r1")
	rev1 := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

	writeDemoChartVersion(t, repoDir, "v1.1.0/r1", "1.1.0", "", "")
	writeChartLifecycle(t, repoDir, "v1.1.0/r1", prepareCommand, prepareWhen, migrateWhen)
	testutil.RunGit(t, repoDir, "add", "-A")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "v1.1.0/r1")
	rev2 := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

	pinRev := rev1
	if pinVer == "v1.1.0/r1" {
		pinRev = rev2
	}
	pinVersion, err := shared.ParseVersion(pinVer)
	require.NoError(t, err)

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
	require.NoError(t, shared.WriteSourcePin(deployDir, "github.com/octocompose/charts", shared.SourcePin{
		URL:         "https://github.com/octocompose/charts.git",
		Branch:      "main",
		Revision:    pinRev,
		SignersHash: octogit.Hash(testutil.SigningHash(t, repoDir, pinRev)),
	}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo", pinVersion))

	binDir := t.TempDir()
	callLog := filepath.Join(t.TempDir(), "engine.log")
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

	testutil.DeploymentRepo(t, deployDir)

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
	require.Len(t, lines, 6, "pre-upgrade, backup create, up, post-upgrade, bounce down+up: %v", lines)

	// pre-upgrade runs from the staged build - the version being deployed -
	// backup create runs before up, and post-upgrade from the build the swap left live.
	stagedDir := filepath.Join(f.deployDir, "builds", "default@incus.new")
	liveDir := filepath.Join(f.deployDir, "builds", "default@incus")
	require.Contains(t, lines[0], "-f "+filepath.Join(stagedDir, "demo-stack", "compose.yaml"))
	require.Contains(t, lines[0], "-f "+filepath.Join(stagedDir, "octo_phases", "pre-upgrade.yaml")+" --os-env run --rm pre-upgrade-1")
	require.Contains(t, lines[1], "backup create --name default@incus-")
	require.Contains(t, lines[2], "up -d --remove-orphans")
	require.Contains(t, lines[3], "-f "+filepath.Join(liveDir, "octo_phases", "post-upgrade.yaml")+" --os-env run --rm post-upgrade-1")

	// The bounce re-creates from the live build, not the deleted .new staging.
	require.Contains(t, lines[4], " down")
	require.Contains(t, lines[4], "-f "+filepath.Join(liveDir, "demo-stack", "compose.yaml"))
	require.Contains(t, lines[5], "up -d --remove-orphans")
	require.Contains(t, lines[5], "-f "+filepath.Join(liveDir, "demo-stack", "compose.yaml"))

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

	gotVer, err := shared.ReadTargetVersion(f.deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", gotVer.String())
}

// TestOctoUpgradeForceRunsManualPhasesWhenUpToDate drives the manual migration
// run: manual-gated steps drop on a plain upgrade, then `octo upgrade --force`
// on the up-to-date deployment runs them from the live build. A dry run prints
// the phases and execs nothing.
func TestOctoUpgradeForceRunsManualPhasesWhenUpToDate(t *testing.T) {
	f := newUpgradeFixturePinned(t, "v1.0.0/r1", "prepare", "", `["manual"]`, `["manual"]`)
	cacheDir := t.TempDir()

	logLines := func() []string {
		t.Helper()
		logBytes, err := os.ReadFile(f.callLog)
		require.NoError(t, err)
		return strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	}

	// Plain upgrade: the manual-gated steps drop everywhere, so no phase
	// reaches the engine; the pin still moves to v1.1.0/r1.
	_, err := f.upgrade(t, cacheDir)
	require.NoError(t, err)
	for _, line := range logLines() {
		require.NotContains(t, line, "run --rm")
	}

	gotVer, err := shared.ReadTargetVersion(f.deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.1.0/r1", gotVer.String())

	// Up to date without --force: nothing runs.
	before := logLines()
	out, err := f.upgrade(t, cacheDir)
	require.NoError(t, err)
	require.Contains(t, out, "already up to date")
	require.Equal(t, before, logLines())

	// Dry run with --force prints the manual phases and execs nothing.
	out, err = f.upgrade(t, cacheDir, "--dry-run", "--force")
	require.NoError(t, err)
	require.Contains(t, out, "phase pre-upgrade: demo/prepare")
	require.Contains(t, out, "phase post-upgrade: demo/migrate")
	require.Equal(t, before, logLines(), "dry run must not reach the engine")

	// The real manual run executes both phases from the live build.
	out, err = f.upgrade(t, cacheDir, "--force")
	require.NoError(t, err)
	require.Contains(t, out, "ran manual phases")
	lines := logLines()
	liveDir := filepath.Join(f.deployDir, "builds", "default@incus")
	require.Contains(t, lines[len(lines)-2], "-f "+filepath.Join(liveDir, "octo_phases", "pre-upgrade.yaml")+" --os-env run --rm pre-upgrade-1")
	require.Contains(t, lines[len(lines)-1], "-f "+filepath.Join(liveDir, "octo_phases", "post-upgrade.yaml")+" --os-env run --rm post-upgrade-1")
}

// TestOctoUpgradeForceIncludesManualGatedSteps covers --force with version
// steps planned: version-gated steps run on the version context alone, and
// --force adds the manual-gated ones - including post-upgrade, whose render
// carries no version context.
func TestOctoUpgradeForceIncludesManualGatedSteps(t *testing.T) {
	newFixture := func() upgradeFixture {
		return newUpgradeFixturePinned(t, "v1.0.0/r1", "prepare", "", `["minor-upgrade", "manual"]`, `["manual"]`)
	}

	// Dry run without --force: the minor-gated pre-upgrade step shows, the
	// manual-gated post-upgrade step does not.
	f := newFixture()
	out, err := f.upgrade(t, t.TempDir(), "--dry-run")
	require.NoError(t, err)
	require.Contains(t, out, "phase pre-upgrade: demo/prepare")
	require.NotContains(t, out, "phase post-upgrade")
	require.NoFileExists(t, f.callLog)

	// Dry run with --force shows both.
	f = newFixture()
	out, err = f.upgrade(t, t.TempDir(), "--dry-run", "--force")
	require.NoError(t, err)
	require.Contains(t, out, "phase pre-upgrade: demo/prepare")
	require.Contains(t, out, "phase post-upgrade: demo/migrate")
	require.NoFileExists(t, f.callLog)

	// Real upgrade without --force: pre-upgrade runs on the version context,
	// post-upgrade drops (its render carries no version context, no manual).
	f = newFixture()
	_, err = f.upgrade(t, t.TempDir())
	require.NoError(t, err)
	logBytes, err := os.ReadFile(f.callLog)
	require.NoError(t, err)
	require.Contains(t, string(logBytes), "run --rm pre-upgrade-1")
	require.NotContains(t, string(logBytes), "run --rm post-upgrade-1")

	// Real upgrade with --force: both phases run.
	f = newFixture()
	_, err = f.upgrade(t, t.TempDir(), "--force")
	require.NoError(t, err)
	logBytes, err = os.ReadFile(f.callLog)
	require.NoError(t, err)
	require.Contains(t, string(logBytes), "run --rm pre-upgrade-1")
	require.Contains(t, string(logBytes), "run --rm post-upgrade-1")
}
