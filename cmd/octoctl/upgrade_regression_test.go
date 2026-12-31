package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/testutil"
)

const demoRepo = "example.com/team/charts"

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
