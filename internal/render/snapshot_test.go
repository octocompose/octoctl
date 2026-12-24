package render

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/octocompose/octoctl/internal/shared"

	"github.com/bradleyjkemp/cupaloy/v2"
	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/testutil"
)

var renderSnapshotter = cupaloy.New(cupaloy.SnapshotSubdirectory(filepath.Join("..", "..", "test", "snapshots", "render")))

func copyFixture(t *testing.T, fixture string, dst string) {
	t.Helper()

	src := testutil.Fixture(t, "deployments", fixture)
	entries, err := os.ReadDir(src)
	require.NoError(t, err)
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(src, e.Name()))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dst, e.Name()), data, 0o600))
	}
}

func signingHash(t *testing.T, repoDir string, rev string) octogit.Hash {
	t.Helper()
	cfg := octogit.Config{Dir: repoDir}
	h, err := octogit.LoadPinHash(t.Context(), cfg, rev)
	require.NoError(t, err)
	return h
}

func TestSnapshotRenderStandalone(t *testing.T) {
	cwd := t.TempDir()
	copyFixture(t, "standalone", cwd)

	res, err := Build(t.Context(), Options{Cwd: cwd, Target: "default@incus", DryRun: true})
	require.NoError(t, err)
	renderSnapshotter.SnapshotT(t, testutil.Normalize(string(res.YAML), map[string]string{cwd: "$CWD"}))
}

func TestSnapshotRenderStandaloneOverlay(t *testing.T) {
	cwd := t.TempDir()
	copyFixture(t, "standalone-overlay", cwd)

	res, err := Build(t.Context(), Options{Cwd: cwd, Target: "default@podman", DryRun: true})
	require.NoError(t, err)
	renderSnapshotter.SnapshotT(t, testutil.Normalize(string(res.YAML), map[string]string{cwd: "$CWD"}))
}

func TestSnapshotRenderChartBacked(t *testing.T) {
	repoDir, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	headRev := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

	cacheDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheDir)

	cwd := t.TempDir()
	copyFixture(t, "chart-backed", cwd)
	require.NoError(t, shared.WriteSourcePin(cwd, "example.com/team/charts", shared.SourcePin{
		URL:         "https://example.com/team/charts.git",
		Branch:      "main",
		Revision:    headRev,
		SignersHash: signingHash(t, repoDir, headRev),
	}))
	require.NoError(t, shared.WriteTargetVersion(cwd, "default@incus", "example.com/team/charts", "apps/demo",
		shared.Version{Semver: "v1.0.0", Revision: 1}))

	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      example.com/team/charts: "+repoDir+"\n"), 0o600))

	res, err := Build(t.Context(), Options{Cwd: cwd, Target: "default@incus", GlobalConfigPath: globalCfg, DryRun: true})
	require.NoError(t, err)
	snap := testutil.Normalize(string(res.YAML), map[string]string{
		cwd:      "$CWD",
		repoDir:  "$REPO",
		cacheDir: "$CACHE",
		headRev:  "$REV",
	})
	renderSnapshotter.SnapshotT(t, snap)
}

func TestSnapshotRenderChartBackedMulti(t *testing.T) {
	repoDir, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	headRev := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

	cacheDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheDir)

	cwd := t.TempDir()
	copyFixture(t, "chart-backed-multi", cwd)
	require.NoError(t, shared.WriteSourcePin(cwd, "example.com/team/charts", shared.SourcePin{
		URL:         "https://example.com/team/charts.git",
		Branch:      "main",
		Revision:    headRev,
		SignersHash: signingHash(t, repoDir, headRev),
	}))
	require.NoError(t, shared.WriteTargetVersion(cwd, "default@incus", "example.com/team/charts", "apps/demo",
		shared.Version{Semver: "v1.0.0", Revision: 1}))
	require.NoError(t, shared.WriteTargetVersion(cwd, "default@incus", "example.com/team/charts", "apps/second",
		shared.Version{Semver: "v1.0.0", Revision: 1}))

	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      example.com/team/charts: "+repoDir+"\n"), 0o600))

	res, err := Build(t.Context(), Options{Cwd: cwd, Target: "default@incus", GlobalConfigPath: globalCfg, DryRun: true})
	require.NoError(t, err)
	require.Len(t, res.Charts, 2)
	snap := testutil.Normalize(string(res.YAML), map[string]string{
		cwd:      "$CWD",
		repoDir:  "$REPO",
		cacheDir: "$CACHE",
		headRev:  "$REV",
	})
	renderSnapshotter.SnapshotT(t, snap)
}
