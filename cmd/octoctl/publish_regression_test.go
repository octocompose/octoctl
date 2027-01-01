package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/testutil"
)

func TestChartPushStartsAtRemoteBase(t *testing.T) {
	runOcto, repoDir, bareOrigin := setupPushForgeTest(t, &fakeForgeAPI{})
	version := filepath.Join(repoDir, "apps", "myapp", "v1.0.0", "r1")
	_, err := runOcto(repoDir, "chart", "init", version)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "UNRELATED"), []byte("x"), 0o600))
	testutil.RunGit(t, repoDir, "add", "UNRELATED")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "unrelated local")
	// The version itself is committed locally too.
	testutil.RunGit(t, repoDir, "add", "-A")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "commit chart")

	_, err = runOcto(repoDir, "chart", "push", version)
	require.NoError(t, err)
	require.Equal(t, "chore(charts): publish apps/myapp/v1.0.0/r1",
		testutil.RunGit(t, bareOrigin, "log", "--format=%s", "main..refs/heads/octo/apps/myapp/v1.0.0/r1"))
	require.NotContains(t, testutil.RunGit(t, bareOrigin, "ls-tree", "-r", "--name-only", "refs/heads/octo/apps/myapp/v1.0.0/r1"), "UNRELATED")
}

func TestChartPushMonorepoOfCommittedChanges(t *testing.T) {
	runOcto, repoDir, bareOrigin := setupMonorepoForgeTest(t, &fakeForgeAPI{})
	excludes := filepath.Join(repoDir, ".git", "info", "exclude")
	require.NoError(t, os.WriteFile(excludes, []byte("NOTE\n"), 0o600))
	for _, app := range []string{"alpha", "beta"} {
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, "apps", app, "NOTE"), []byte("x"), 0o600))
		// Tracked although locally ignored: it still has to be published.
		testutil.RunGit(t, repoDir, "add", "-f", "apps/"+app+"/NOTE")
		testutil.RunGit(t, repoDir, "commit", "-S", "-m", "note "+app)
	}

	_, err := runOcto(repoDir, "chart", "push", repoDir)
	require.NoError(t, err)
	for _, app := range []string{"alpha", "beta"} {
		require.Equal(t, "apps/"+app+"/NOTE",
			testutil.RunGit(t, bareOrigin, "diff", "--name-only", "main", "refs/heads/octo/apps/"+app))
	}
}

func TestChartPushMonorepoPublishesDeletions(t *testing.T) {
	runOcto, repoDir, bareOrigin := setupMonorepoForgeTest(t, &fakeForgeAPI{})
	require.NoError(t, os.RemoveAll(filepath.Join(repoDir, "apps", "beta")))

	_, err := runOcto(repoDir, "chart", "push", repoDir)
	require.NoError(t, err)
	branch := testutil.RunGit(t, bareOrigin, "for-each-ref", "--format=%(refname)", "refs/heads/octo")
	require.NotContains(t, testutil.RunGit(t, bareOrigin, "ls-tree", "-r", "--name-only", branch), "apps/beta")
}

func TestChartPushMonorepoReportsUnreadableTree(t *testing.T) {
	runOcto, repoDir, _ := setupMonorepoForgeTest(t, &fakeForgeAPI{})
	unreadable := filepath.Join(repoDir, "NEW")
	require.NoError(t, os.Mkdir(unreadable, 0o000))
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o700) }) //nolint:gosec // restored for cleanup

	out, err := runOcto(repoDir, "chart", "push", "--dry-run", repoDir)
	require.Error(t, err, out)
	require.ErrorContains(t, err, "NEW")
}

func TestChartRevokeCommitsOnlyTheRevocation(t *testing.T) {
	f := setupMergeFixture(t)
	_, secondPub := testutil.GenSSHKeyPair(t, t.TempDir(), "second")
	testutil.WriteDualSigningKey(t, f.maintRepo, secondPub)
	testutil.RunGit(t, f.maintRepo, "add", "-A")
	testutil.RunGit(t, f.maintRepo, "commit", "-S", "-m", "add second key")
	require.NoError(t, os.WriteFile(filepath.Join(f.maintRepo, "wip"), []byte("x"), 0o600))
	testutil.RunGit(t, f.maintRepo, "add", "wip")

	_, err := runOctoCmd(t, f.maintRepo, "", "chart", "revoke", testutil.PubKeyFingerprint(t, secondPub))
	require.NoError(t, err)
	files := testutil.RunGit(t, f.maintRepo, "show", "--name-only", "--format=", "HEAD")
	require.Contains(t, files, "expiry")
	require.NotContains(t, files, "wip")
	require.FileExists(t, filepath.Join(f.maintRepo, "wip"))
	_, err = octogit.Verify(t.Context(), octogit.Config{Dir: f.maintRepo}, "", "HEAD")
	require.NoError(t, err)
}

func TestChartMergeRevalidatesAppsOnModuleChange(t *testing.T) {
	f := setupMergeFixture(t)
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr")
	module := filepath.Join(f.contribRepo, "cue.mod", "module.cue")
	require.NoError(t, os.WriteFile(module, []byte("module: \"example.com/broken/charts\"\nlanguage: version: \"v0.99.0\"\n"), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "-A")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "bump language")
	pushPRBranch(t, f.contribRepo, 1, "pr")

	_, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--dry-run", "1")
	require.ErrorContains(t, err, "validating apps/ after")
}

func TestChartCopyRewritesOnlyItsOwnVersion(t *testing.T) {
	runOcto, repoDir, _ := setupMonorepoForgeTest(t, &fakeForgeAPI{})
	source := filepath.Join(repoDir, "apps", "alpha", "v1.0.0", "r1")
	services := `package alpha

services: {
	app: {
		image:   *"docker.io/acme/alpha:v1.0.0-alpine" | string
		restart: *"always" | string
		environment: {
			PEER:  "10.1.0.0"
			PROTO: "1.0.0"
		}
	}
	db: image: "docker.io/acme/db:11.0.0"
}
`
	require.NoError(t, os.WriteFile(filepath.Join(source, "services.cue"), []byte(services), 0o600))
	ref := render.ReadCueModulePath(repoDir) + "/apps/alpha@"
	example := filepath.Join("examples", "full", "compose.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(source, example)), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(source, example),
		[]byte("name: full\nx-octocompose:\n  charts:\n    - chart: "+ref+"v1.0.0/r1\n"), 0o600))

	for _, ver := range []string{"v1.0.0/r2", "v1.2.0/r1"} {
		_, err := runOcto(repoDir, "chart", "copy", source, ver)
		require.NoError(t, err)
		dest := filepath.Join(repoDir, "apps", "alpha", filepath.FromSlash(ver))
		data, err := os.ReadFile(filepath.Join(dest, example))
		require.NoError(t, err)
		require.Contains(t, string(data), "- chart: "+ref+ver+"\n")

		data, err = os.ReadFile(filepath.Join(dest, "services.cue"))
		require.NoError(t, err)
		semver, _, _ := strings.Cut(ver, "/")
		require.Equal(t, strings.Replace(services, "alpha:v1.0.0-", "alpha:"+semver+"-", 1), string(data))
	}
	data, err := os.ReadFile(filepath.Join(repoDir, "apps", "alpha", "v1.2.0", "r1", "chart.cue"))
	require.NoError(t, err)
	require.Contains(t, string(data), `"1.2.0"`)
}
