package main

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/publish"
	"github.com/octocompose/octoctl/internal/testutil"
)

// A forge that cannot see the repo (private, no token) answers "not found";
// the git check must still catch a published version.
func TestChartPushImmutabilityFallsBackToGit(t *testing.T) {
	runOcto, repoDir, _ := setupPushForgeTest(t, &fakeForgeAPI{})
	version := filepath.Join(repoDir, "apps", "myapp", "v1.0.0", "r1")
	_, err := runOcto(repoDir, "chart", "init", version)
	require.NoError(t, err)
	testutil.RunGit(t, repoDir, "add", "-A")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "publish")
	testutil.RunGit(t, repoDir, "push", "origin", "main")

	_, err = runOcto(repoDir, "chart", "push", "--dry-run", version)
	require.ErrorIs(t, err, publish.ErrAlreadyPublished)
}
