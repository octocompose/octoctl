package main

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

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

func TestChartMergeRefusesToBreakTheChain(t *testing.T) {
	for _, strategy := range []string{"squash", "merge"} {
		t.Run(strategy, func(t *testing.T) {
			f := setupMergeFixture(t)
			_, secondPub := testutil.GenSSHKeyPair(t, t.TempDir(), "second")
			secondUUID := testutil.WriteDualSigningKey(t, f.maintRepo, secondPub)
			testutil.RunGit(t, f.maintRepo, "add", "-A")
			testutil.RunGit(t, f.maintRepo, "commit", "-S", "-m", "add second key")
			testutil.RunGit(t, f.maintRepo, "push", "origin", "main")
			base := testutil.RunGit(t, f.bareOrigin, "rev-parse", "main")

			testutil.RunGit(t, f.contribRepo, "pull")
			testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr")
			testutil.RunGit(t, f.contribRepo, "rm", "-r", "signing/maintainer/"+secondUUID, "signing/signer/"+secondUUID)
			testutil.RunGit(t, f.contribRepo, "commit", "-m", "drop key")
			pushPRBranch(t, f.contribRepo, 1, "pr")

			_, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "--strategy", strategy, "1")
			require.ErrorIs(t, err, octogit.ErrInvalidRevocation)
			require.Equal(t, base, testutil.RunGit(t, f.bareOrigin, "rev-parse", "main"))
		})
	}
}

func TestChartCopyRefusesItsOwnSource(t *testing.T) {
	runOcto, repoDir, _ := setupMonorepoForgeTest(t, &fakeForgeAPI{})
	source := filepath.Join(repoDir, "apps", "alpha", "v1.0.0", "r1")
	_, err := runOcto(repoDir, "chart", "copy", "--force", source, "v1.0.0/r1")
	require.ErrorContains(t, err, "is the source")
	require.FileExists(t, filepath.Join(source, "chart.cue"))
}
