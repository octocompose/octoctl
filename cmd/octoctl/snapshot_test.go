package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/bradleyjkemp/cupaloy/v2"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/testutil"
	"github.com/octocompose/octoctl/internal/trust"
)

var cliSnapshotter = cupaloy.New(cupaloy.SnapshotSubdirectory(filepath.Join("..", "..", "test", "snapshots", "cmd")))

func runCmdAt(t *testing.T, cwd string, globalCfg string, args ...string) (string, error) {
	t.Helper()

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(cwd, args)
	eng.GlobalConfigPath = globalCfg
	eng.Out = &out
	eng.Err = &errBuf
	err := run(context.Background(), eng)

	return out.String(), err
}

// normalizeCLI replaces absolute paths and revision SHAs with placeholders.
func normalizeCLI(s string, cwd string, extra map[string]string) string {
	repl := map[string]string{cwd: "$CWD"}
	for k, v := range extra {
		repl[k] = v
	}

	return testutil.Normalize(s, repl)
}

func TestSnapshotConfigShow(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")

	cases := []struct {
		name    string
		fixture string
		target  string
	}{
		{"standalone", "standalone", "default@incus"},
		{"standalone-overlay-podman", "standalone-overlay", "default@podman"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			src := testutil.Fixture(t, "deployments", tc.fixture)
			entries, err := os.ReadDir(src)
			require.NoError(t, err)
			for _, e := range entries {
				data, err := os.ReadFile(filepath.Join(src, e.Name()))
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(cwd, e.Name()), data, 0o600))
			}

			out, err := runCmdAt(t, cwd, "", "octo", "config", "show", "--target", tc.target)
			require.NoError(t, err)
			cliSnapshotter.SnapshotT(t, normalizeCLI(out, cwd, nil))
		})
	}
}

func TestSnapshotConfigValidateJSON(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")

	cwd := t.TempDir()
	data, err := os.ReadFile(testutil.Fixture(t, "deployments", "standalone", "compose.yaml"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), data, 0o600))

	out, err := runCmdAt(t, cwd, "", "octo", "config", "validate", "--target", "default@incus", "--json")
	require.NoError(t, err)
	cliSnapshotter.SnapshotT(t, normalizeCLI(out, cwd, nil))
}

func TestSnapshotHelp(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	// Empty PATH: with no engine installed, --help prints octoctl's own help
	// instead of being forwarded to an engine.
	t.Setenv("PATH", t.TempDir())

	out, err := runCmdAt(t, t.TempDir(), "", "--help")
	require.NoError(t, err)
	cliSnapshotter.SnapshotT(t, out)
}

func TestSnapshotConfigShowChartBacked(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")

	repoDir, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	headRev := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

	cacheDir := t.TempDir()
	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      example.com/team/charts: "+repoDir+"\n"), 0o600))

	cwd := t.TempDir()
	data, err := os.ReadFile(testutil.Fixture(t, "deployments", "chart-backed", "compose.yaml"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), data, 0o600))
	require.NoError(t, git.WriteSourcePin(cwd, "example.com/team/charts", git.SourcePin{
		URL:      "https://example.com/team/charts.git",
		Branch:   "main",
		Revision: headRev,
	}))
	signers, err := trust.LoadSigners(filepath.Join(repoDir, "signers"))
	require.NoError(t, err)
	require.NoError(t, trust.ReplaceSigners(trust.SignersDir(cwd, "example.com/team/charts"), signers))
	require.NoError(t, git.WriteTargetVersion(cwd, "default@incus", "example.com/team/charts", "apps/demo",
		git.Version{Semver: "v1.0.0", Revision: 1}))

	t.Setenv("XDG_CACHE_HOME", cacheDir) // config show resolves the chart via the default cache dir
	var outBuf, errBuf bytes.Buffer
	eng := octo.NewEngine(cwd, []string{"octo", "config", "show", "--target", "default@incus"})
	eng.GlobalConfigPath = globalCfg
	eng.Out = &outBuf
	eng.Err = &errBuf
	err = run(context.Background(), eng)
	require.NoError(t, err)
	out := outBuf.String()
	snap := normalizeCLI(out, cwd, map[string]string{
		repoDir:                               "$REPO",
		cacheDir:                              "$CACHE",
		headRev:                               "$REV",
		"https://example.com/team/charts.git": "$REPO_URL",
	})
	cliSnapshotter.SnapshotT(t, snap)
}

func TestSnapshotConfigShowChartBackedMulti(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")

	repoDir, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	headRev := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

	cacheDir := t.TempDir()
	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      example.com/team/charts: "+repoDir+"\n"), 0o600))

	cwd := t.TempDir()
	data, err := os.ReadFile(testutil.Fixture(t, "deployments", "chart-backed-multi", "compose.yaml"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), data, 0o600))
	require.NoError(t, git.WriteSourcePin(cwd, "example.com/team/charts", git.SourcePin{
		URL:      "https://example.com/team/charts.git",
		Branch:   "main",
		Revision: headRev,
	}))
	signers, err := trust.LoadSigners(filepath.Join(repoDir, "signers"))
	require.NoError(t, err)
	require.NoError(t, trust.ReplaceSigners(trust.SignersDir(cwd, "example.com/team/charts"), signers))
	require.NoError(t, git.WriteTargetVersion(cwd, "default@incus", "example.com/team/charts", "apps/demo",
		git.Version{Semver: "v1.0.0", Revision: 1}))
	require.NoError(t, git.WriteTargetVersion(cwd, "default@incus", "example.com/team/charts", "apps/second",
		git.Version{Semver: "v1.0.0", Revision: 1}))

	t.Setenv("XDG_CACHE_HOME", cacheDir)
	var outBuf, errBuf bytes.Buffer
	eng := octo.NewEngine(cwd, []string{"octo", "config", "show", "--target", "default@incus"})
	eng.GlobalConfigPath = globalCfg
	eng.Out = &outBuf
	eng.Err = &errBuf
	err = run(context.Background(), eng)
	require.NoError(t, err)
	out := outBuf.String()
	snap := normalizeCLI(out, cwd, map[string]string{
		repoDir:                               "$REPO",
		cacheDir:                              "$CACHE",
		headRev:                               "$REV",
		"https://example.com/team/charts.git": "$REPO_URL",
	})
	cliSnapshotter.SnapshotT(t, snap)
}
