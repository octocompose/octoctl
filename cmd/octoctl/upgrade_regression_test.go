package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/testutil"
)

const demoRepo = "example.com/team/charts"

// requireDemoRolledBack checks that pins, live build and git state are the
// ones from before the upgrade, and that the old image was deployed last.
func requireDemoRolledBack(t *testing.T, deployDir string, callLog string) {
	t.Helper()

	version, err := shared.ReadTargetVersion(deployDir, "default@incus", demoRepo, "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", version.String())
	data, err := os.ReadFile(filepath.Join(liveBuild(deployDir), "demo-stack", "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(data), "nginx:1.27")
	require.NotContains(t, string(data), "nginx:1.27.10")
	require.NoDirExists(t, liveBuild(deployDir)+".new")
	require.NoDirExists(t, liveBuild(deployDir)+".old")
	require.Empty(t, testutil.RunGit(t, deployDir, "status", "--porcelain"))
	calls := engineCalls(t, callLog)
	last := calls[len(calls)-1]
	require.Contains(t, last, "up -d")
	require.NotContains(t, last, "nginx:1.27.10")
}

func TestOctoUpgradeFailedSwapRollsBack(t *testing.T) {
	deployDir, cacheDir, callLog := setupDemoUpgrade(t)
	_, err := runOcto(t, deployDir, "up")
	require.NoError(t, err)

	t.Setenv("BREAK_SWAP", filepath.Join(t.TempDir(), "broken"))
	_, err = runUpgrade(t, deployDir, cacheDir)
	require.ErrorContains(t, err, "swapping the staged build")
	requireDemoRolledBack(t, deployDir, callLog)
}

// interruptOn sends the process a SIGINT once marker was written to it.
type interruptOn struct {
	bytes.Buffer
	marker string
	sent   bool
}

func (w *interruptOn) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if !w.sent && strings.Contains(w.String(), w.marker) {
		w.sent = true
		_ = syscall.Kill(syscall.Getpid(), syscall.SIGINT)
		time.Sleep(200 * time.Millisecond)
	}

	return n, err
}

func TestOctoUpgradeInterruptedBetweenStepsRollsBack(t *testing.T) {
	deployDir, cacheDir, callLog := setupDemoUpgrade(t)
	_, err := runOcto(t, deployDir, "up")
	require.NoError(t, err)

	eng := octo.NewEngine(deployDir, []string{"octo", "upgrade", "--cache-dir", cacheDir})
	eng.GlobalConfigPath = ""
	eng.Out = &interruptOn{marker: "to v1.1.0/r10\n"}
	eng.Err = &bytes.Buffer{}
	err = run(context.Background(), eng)
	require.ErrorContains(t, err, "interrupted")
	requireDemoRolledBack(t, deployDir, callLog)
}

func TestOctoUpgradeStepsRenderContextGatedFeatures(t *testing.T) {
	deployDir, cacheDir, callLog := setupDemoUpgrade(t)
	composeFile := filepath.Join(deployDir, "compose.yaml")
	data, err := os.ReadFile(composeFile)
	require.NoError(t, err)
	_, rest, ok := strings.Cut(string(data), demoRepo+": ")
	require.True(t, ok)
	repoDir := strings.TrimSpace(rest)

	feature := filepath.Join(repoDir, "features", "zzz-second", "r1", "feature.cue")
	require.NoError(t, os.MkdirAll(filepath.Dir(feature), 0o750))
	require.NoError(t, os.WriteFile(feature, []byte(testSecondFeature), 0o600))
	testutil.RunGit(t, repoDir, "add", "-A")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "feature")
	head := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")
	require.NoError(t, shared.WriteSourcePin(deployDir, demoRepo, shared.SourcePin{
		URL: "https://example.com/team/charts.git", Branch: "main", Revision: head,
		SignersHash: octogit.Hash(testutil.SigningHash(t, repoDir, head)),
	}))
	require.NoError(t, os.WriteFile(composeFile, []byte(strings.TrimRight(string(data), "\n")+`
    features:
      zzz-second:
        incus:
          local: {}
`), 0o600))
	testutil.RunGit(t, deployDir, "add", "-A")
	testutil.RunGit(t, deployDir, "commit", "-S", "-m", "feature")

	_, err = runUpgrade(t, deployDir, cacheDir)
	require.NoError(t, err)
	ups := 0
	for _, call := range engineCalls(t, callLog) {
		if strings.Contains(call, "up -d") {
			ups++
			require.Contains(t, call, "compose.zzz-second.yaml")
		}
	}
	require.Equal(t, 3, ups)
}
