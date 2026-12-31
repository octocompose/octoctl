package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/octocompose/octoctl/internal/shared"

	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/testutil"
)

// setupDemoUpgrade pins the demo chart at v1.0.0/r1 - planning the two steps
// v1.1.0/r10 and v2.0.0/r3 - and logs every engine call with its rendered
// image, failing the up whose image contains $FAIL_ON after logging it. With
// $BREAK_SWAP naming a marker file, the first up removes the build it ran from.
func setupDemoUpgrade(t *testing.T) (deployDir string, cacheDir string, callLog string) {
	t.Helper()
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")
	t.Setenv("FAIL_ON", "")
	t.Setenv("BREAK_SWAP", "")
	// Renders outside the upgrade command fall back to the user cache dir.
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	repoDir, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	headRev := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

	deployDir = t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: demo-stack
x-octocompose:
  charts:
    - chart: example.com/team/charts/apps/demo
      values:
        public_uri: https://demo.example.com
  octoctl:
    repos:
      rewrite:
        example.com/team/charts: `+repoDir+`
`), 0o600))
	require.NoError(t, shared.WriteSourcePin(deployDir, "example.com/team/charts", shared.SourcePin{
		URL:         "https://example.com/team/charts.git",
		Branch:      "main",
		Revision:    headRev,
		SignersHash: octogit.Hash(testutil.SigningHash(t, repoDir, headRev)),
	}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo",
		shared.Version{Semver: "v1.0.0", Revision: 1}))

	cacheDir = t.TempDir()
	callLog = filepath.Join(t.TempDir(), "engine.log")

	binDir := t.TempDir()
	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
img=""
if [ "$1" = "-f" ] && [ -f "$2" ]; then
  img=$(grep -o 'nginx:[^ "]*' "$2" | tr '\n' ',')
fi
printf '%s | %s\n' "$*" "$img" >> "`+callLog+`"
case "$*" in
  *"up -d"*)
    if [ -n "$BREAK_SWAP" ] && [ ! -e "$BREAK_SWAP" ]; then
      touch "$BREAK_SWAP"
      rm -rf "$(dirname "$(dirname "$2")")"
    fi
    if [ -n "$FAIL_ON" ]; then
      case "$img" in
        *"$FAIL_ON"*) exit 1 ;;
      esac
    fi
    ;;
esac
`)
	path, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+path)

	testutil.DeploymentRepo(t, deployDir)

	return deployDir, cacheDir, callLog
}

func runOcto(t *testing.T, deployDir string, args ...string) (string, error) {
	t.Helper()

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(deployDir, args)
	eng.GlobalConfigPath = ""
	eng.Out = &out
	eng.Err = &errBuf
	err := run(context.Background(), eng)

	return out.String(), err
}

func engineCalls(t *testing.T, callLog string) []string {
	t.Helper()

	data, err := os.ReadFile(callLog)
	require.NoError(t, err)

	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func liveBuild(deployDir string) string {
	return filepath.Join(deployDir, "builds", "default@incus")
}

func TestOctoUpgradeSwapsTheStagedBuildIn(t *testing.T) {
	deployDir, cacheDir, _ := setupDemoUpgrade(t)

	_, err := runOcto(t, deployDir, "up")
	require.NoError(t, err)

	out, err := runUpgrade(t, deployDir, cacheDir)
	require.NoError(t, err)
	require.Contains(t, out, "upgraded default@incus to v1.1.0/r10")
	require.Contains(t, out, "upgraded default@incus to v2.0.0/r3")

	require.NoDirExists(t, liveBuild(deployDir)+".new")
	require.NoDirExists(t, liveBuild(deployDir)+".old")

	data, err := os.ReadFile(filepath.Join(liveBuild(deployDir), "demo-stack", "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(data), "nginx:2.0.0-r3")

	version, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v2.0.0/r3", version.String())

	log := testutil.RunGit(t, deployDir, "log", "--format=%s")
	require.Contains(t, log, "upgrade: default@incus")
	require.Empty(t, testutil.RunGit(t, deployDir, "status", "--porcelain"))
}

func TestOctoUpgradeFirstStepFailureRedeploysTheRestoredBuild(t *testing.T) {
	deployDir, cacheDir, callLog := setupDemoUpgrade(t)

	_, err := runOcto(t, deployDir, "up")
	require.NoError(t, err)
	liveFile := filepath.Join(liveBuild(deployDir), "demo-stack", "compose.yaml")
	before, err := os.ReadFile(liveFile)
	require.NoError(t, err)
	require.Contains(t, string(before), "nginx:1.27")

	t.Setenv("FAIL_ON", "nginx:1.27.10")
	out, err := runUpgrade(t, deployDir, cacheDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "upgrade step v1.1.0/r10 failed (target remains at v1.0.0/r1)")
	require.Contains(t, out, "restored to their pre-upgrade state")

	require.NoDirExists(t, liveBuild(deployDir)+".new")
	require.NoDirExists(t, liveBuild(deployDir)+".old")
	after, err := os.ReadFile(liveFile)
	require.NoError(t, err)
	require.Equal(t, string(before), string(after))

	version, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", version.String())

	calls := engineCalls(t, callLog)
	require.Len(t, calls, 8)
	require.Contains(t, calls[1], "backup create --name default@incus-")
	require.Contains(t, calls[2], "nginx:1.27.10")
	require.Contains(t, calls[3], " stop ")
	require.Contains(t, calls[4], "backup restore --name default@incus-")
	require.Contains(t, calls[4], "--yes")
	require.Contains(t, calls[5], "up -d --remove-orphans")
	require.Contains(t, calls[5], "nginx:1.27")
	require.NotContains(t, calls[5], "nginx:1.27.10")

	// The rollback ends with a down+up bounce from the live build.
	require.Contains(t, calls[6], " down")
	require.Contains(t, calls[7], "up -d --remove-orphans")
	for _, c := range calls[6:] {
		require.Contains(t, c, filepath.Join(liveBuild(deployDir), "demo-stack"))
		require.NotContains(t, c, ".new")
	}
}

func TestOctoUpgradeSecondStepFailureRestoresTheOriginalPin(t *testing.T) {
	deployDir, cacheDir, callLog := setupDemoUpgrade(t)

	_, err := runOcto(t, deployDir, "up")
	require.NoError(t, err)
	before, err := os.ReadFile(filepath.Join(liveBuild(deployDir), "demo-stack", "compose.yaml"))
	require.NoError(t, err)

	t.Setenv("FAIL_ON", "nginx:2.0.0-r3")
	_, err = runUpgrade(t, deployDir, cacheDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "upgrade step v2.0.0/r3 failed (target remains at v1.0.0/r1)")

	live, err := os.ReadFile(filepath.Join(liveBuild(deployDir), "demo-stack", "compose.yaml"))
	require.NoError(t, err)
	require.Equal(t, string(before), string(live))
	require.NotContains(t, string(live), "nginx:1.27.10")

	version, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", version.String())

	calls := engineCalls(t, callLog)
	require.Len(t, calls, 9)
	require.Contains(t, calls[1], "backup create --name default@incus-")
	require.Contains(t, calls[2], "nginx:1.27.10")
	require.Contains(t, calls[3], "nginx:2.0.0-r3")
	require.Contains(t, calls[4], " stop ")
	require.Contains(t, calls[5], "backup restore --name default@incus-")
	require.Contains(t, calls[5], "--yes")
	require.Contains(t, calls[6], "up -d --remove-orphans")
	require.Contains(t, calls[6], "nginx:1.27")
	require.NotContains(t, calls[6], "nginx:1.27.10")

	// The rollback ends with a down+up bounce from the live build.
	require.Contains(t, calls[7], " down")
	require.Contains(t, calls[8], "up -d --remove-orphans")
	for _, c := range calls[7:] {
		require.Contains(t, c, filepath.Join(liveBuild(deployDir), "demo-stack"))
		require.NotContains(t, c, ".new")
	}
}

func TestOctoUpgradeFailedSourcePinRedeploysNothing(t *testing.T) {
	deployDir, cacheDir, callLog := setupDemoUpgrade(t)

	_, err := runOcto(t, deployDir, "up")
	require.NoError(t, err)

	sourcesDir := filepath.Join(deployDir, "octocompose", "sources", "example.com", "team", "charts")
	require.NoError(t, os.Chmod(sourcesDir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(sourcesDir, 0o750) })

	out, err := runUpgrade(t, deployDir, cacheDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "permission denied")
	require.Contains(t, out, "restored to their pre-upgrade state")

	calls := engineCalls(t, callLog)
	require.Len(t, calls, 1)
}

func TestOctoUpgradeKeepFailedKeepsTheFailedRender(t *testing.T) {
	deployDir, cacheDir, callLog := setupDemoUpgrade(t)

	_, err := runOcto(t, deployDir, "up")
	require.NoError(t, err)

	t.Setenv("FAIL_ON", "nginx:1.27.10")
	out, err := runUpgrade(t, deployDir, cacheDir, "--keep-failed")
	require.Error(t, err)

	failed := liveBuild(deployDir) + ".failed"
	require.DirExists(t, failed)
	require.NoDirExists(t, liveBuild(deployDir)+".new")
	require.Contains(t, out, "kept the failed build at "+failed)
	require.Contains(t, err.Error(), "kept the failed build at "+failed)

	kept, err := os.ReadFile(filepath.Join(failed, "demo-stack", "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(kept), "nginx:1.27.10")

	// A second failure replaces the kept build.
	marker := filepath.Join(failed, "marker")
	require.NoError(t, os.WriteFile(marker, []byte("older\n"), 0o600))
	_, err = runUpgrade(t, deployDir, cacheDir, "--keep-failed")
	require.Error(t, err)
	require.NoFileExists(t, marker)
	require.DirExists(t, failed)

	// Neither a following upgrade nor a following octo up deletes it.
	t.Setenv("FAIL_ON", "")
	_, err = runUpgrade(t, deployDir, cacheDir)
	require.NoError(t, err)
	require.DirExists(t, failed)

	_, err = runOcto(t, deployDir, "up")
	require.NoError(t, err)
	require.DirExists(t, failed)

	calls := engineCalls(t, callLog)
	require.Contains(t, calls[len(calls)-1], "nginx:2.0.0-r3")
}

func TestOctoUpRepairsAnInterruptedSwap(t *testing.T) {
	deployDir, _, callLog := setupDemoUpgrade(t)

	_, err := runOcto(t, deployDir, "up")
	require.NoError(t, err)

	// Crash between the two renames: the live build is gone, the previous one
	// sits in .old and a complete staging dir is left behind.
	live := liveBuild(deployDir)
	require.NoError(t, os.Rename(live, live+".old"))
	require.NoError(t, os.WriteFile(filepath.Join(live+".old", "demo-stack", "marker"), []byte("restored\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(live+".new", "demo"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(live+".new", "demo", "compose.yaml"), []byte("name: demo-stack\nservices: {}\n"), 0o600))

	_, err = runOcto(t, deployDir, "up")
	require.NoError(t, err)

	require.DirExists(t, live)
	require.FileExists(t, filepath.Join(live, "demo-stack", "marker"))
	require.NoDirExists(t, live+".new")
	require.NoDirExists(t, live+".old")

	calls := engineCalls(t, callLog)
	require.Len(t, calls, 2)
	require.Contains(t, calls[1], "nginx:1.27")
}

func TestReadPreviousBuildReadsTheLiveBuildBesideTransients(t *testing.T) {
	deployDir := t.TempDir()
	live := liveBuild(deployDir)
	require.NoError(t, os.MkdirAll(filepath.Join(live, "demo"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(live, "demo", "compose.yaml"), []byte("name: live\n"), 0o600))
	for _, dir := range []string{live + ".new", live + ".old"} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "demo"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "demo", "compose.yaml"), []byte("name: transient\n"), 0o600))
	}

	data, err := readPreviousBuild(deployDir, "default@incus", "demo")
	require.NoError(t, err)
	require.Equal(t, "name: live\n", string(data))
}
