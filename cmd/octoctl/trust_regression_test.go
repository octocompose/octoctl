package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/publish"
	"github.com/octocompose/octoctl/internal/shared"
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

func TestInitAddChartVerifiesFromExistingPin(t *testing.T) {
	remote, _, _ := setupSignedChartsRemote(t)
	rev := testutil.RunGit(t, remote, "rev-parse", "HEAD")
	deployDir, _, globalCfg := setupPullDeployment(t, remote, rev)
	composeYAML := "name: d\nx-octocompose:\n  charts:\n    - chart: example.com/team/charts/apps/demo\n"
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(composeYAML), 0o600))
	testutil.RunGit(t, deployDir, "add", "-A")
	testutil.RunGit(t, deployDir, "commit", "-S", "-m", "compose")
	before, err := shared.ReadSourcePin(deployDir, testChartsRepo)
	require.NoError(t, err)

	add := func(cfg string) error {
		_, err := runOctoCmd(t, deployDir, cfg, "init", "--yes", "-o", "docker", "--cache-dir", t.TempDir(), testChartsRepo+"/apps/demo", deployDir)
		return err
	}

	// Same repo name, foreign signers.
	foreign, _, _ := setupSignedChartsRemote(t)
	data, err := os.ReadFile(globalCfg)
	require.NoError(t, err)
	foreignCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(foreignCfg, []byte(strings.ReplaceAll(string(data), remote, foreign)), 0o600))
	require.Error(t, add(foreignCfg))
	after, err := shared.ReadSourcePin(deployDir, testChartsRepo)
	require.NoError(t, err)
	require.Equal(t, before, after)

	// A descendant of the pinned revision still adds.
	testutil.RunGit(t, remote, "commit", "-S", "--allow-empty", "-m", "more")
	require.NoError(t, add(globalCfg))
	after, err = shared.ReadSourcePin(deployDir, testChartsRepo)
	require.NoError(t, err)
	require.Equal(t, testutil.RunGit(t, remote, "rev-parse", "HEAD"), after.Revision)
}

func TestDeploymentCommitHoldsOnlyWrittenPaths(t *testing.T) {
	remote, _, _ := setupSignedChartsRemote(t)
	rev := testutil.RunGit(t, remote, "rev-parse", "HEAD")
	deployDir, cacheDir, globalCfg := setupPullDeployment(t, remote, rev)
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "secret.txt"), []byte("PW=hunter2\n"), 0o600))
	testutil.RunGit(t, remote, "commit", "-S", "--allow-empty", "-m", "more")

	_, err := runOctoCmd(t, deployDir, globalCfg, "pull", "--cache-dir", cacheDir)
	require.NoError(t, err)
	require.Equal(t, "octocompose/sources/"+testChartsRepo+"/revision",
		testutil.RunGit(t, deployDir, "show", "--name-only", "--format=", "HEAD"))
	require.Equal(t, "?? secret.txt", testutil.RunGit(t, deployDir, "status", "--porcelain"))

	// A commit that fails verification is undone without touching other edits:
	// revoking the only maintainer breaks the chain.
	head := testutil.RunGit(t, deployDir, "rev-parse", "HEAD")
	gitignore := filepath.Join(deployDir, ".gitignore")
	require.NoError(t, os.WriteFile(gitignore, []byte("edited\n"), 0o600))
	keys, err := octogit.LoadKeys(t.Context(), octogit.Config{Dir: deployDir}, "HEAD")
	require.NoError(t, err)
	_, err = runOctoCmd(t, deployDir, globalCfg, "trust", "remove", keys[0].Fingerprint)
	require.ErrorIs(t, err, octogit.ErrNoKeys)
	require.Equal(t, head, testutil.RunGit(t, deployDir, "rev-parse", "main"))
	data, err := os.ReadFile(gitignore)
	require.NoError(t, err)
	require.Equal(t, "edited\n", string(data))
}

func TestInitForceKeepsDeploymentOnFailure(t *testing.T) {
	testutil.GitIdentity(t)
	remote, _, _ := setupSignedChartsRemote(t)
	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      "+testChartsRepo+": "+remote+"\n"), 0o600))
	base := t.TempDir()
	deployDir := filepath.Join(base, "stack")
	precious := filepath.Join(deployDir, "precious")
	require.NoError(t, os.MkdirAll(deployDir, 0o750))
	require.NoError(t, os.WriteFile(precious, []byte("x"), 0o600))

	force := func(args ...string) error {
		_, err := runOctoCmd(t, base, globalCfg, append([]string{"init", "--yes", "--force", "--format", "yaml", "-o", "docker", "--cache-dir", t.TempDir()}, args...)...)
		return err
	}
	require.Error(t, force("localhost:1/o/r/apps/x@v1.0.0", deployDir))
	require.FileExists(t, precious)
	require.Error(t, force("--values", "missing.yaml", testChartsRepo+"/apps/demo", deployDir))
	require.FileExists(t, precious)

	require.NoError(t, force(testChartsRepo+"/apps/demo", deployDir))
	require.NoFileExists(t, precious)
	require.Empty(t, testutil.RunGit(t, deployDir, "status", "--porcelain"))
	entries, err := os.ReadDir(base)
	require.NoError(t, err)
	for _, e := range entries {
		require.NotContains(t, e.Name(), "octoctl-init")
	}
}

func TestInitTargetForceKeepsTargetOnFailure(t *testing.T) {
	deployDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte("name: d\nservices: {a: {image: nginx}}\n"), 0o600))
	vars := filepath.Join(deployDir, "octocompose", "targets", "default@docker", "context")
	require.NoError(t, os.MkdirAll(filepath.Dir(vars), 0o750))
	require.NoError(t, os.WriteFile(vars, []byte("prod\n"), 0o600))
	testutil.DeploymentRepo(t, deployDir)

	// Unregistered key: the closing commit fails after the target was replaced.
	priv, _ := testutil.GenSSHKeyPair(t, t.TempDir(), "other")
	testutil.RunGit(t, deployDir, "config", "user.signingkey", priv)

	_, err := runOctoCmd(t, deployDir, "", "init", "--yes", "--force", "-o", "docker")
	require.ErrorContains(t, err, "not an active deployment signer")
	data, err := os.ReadFile(vars)
	require.NoError(t, err)
	require.Equal(t, "prod\n", string(data))
}

func TestChartCopyRefusesItsOwnSource(t *testing.T) {
	runOcto, repoDir, _ := setupMonorepoForgeTest(t, &fakeForgeAPI{})
	source := filepath.Join(repoDir, "apps", "alpha", "v1.0.0", "r1")
	_, err := runOcto(repoDir, "chart", "copy", "--force", source, "v1.0.0/r1")
	require.ErrorContains(t, err, "is the source")
	require.FileExists(t, filepath.Join(source, "chart.cue"))
}
