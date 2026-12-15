package initx_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/initx"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/testutil"
)

// branchVanityHost serves the octocompose.dev shape: every path answers with
// the meta of the longest prefix it knows, the host root on the default branch
// and /v1 on branch v1.
func branchVanityHost(t *testing.T) string {
	t.Helper()

	var host string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix, branch := host, ""
		if r.URL.Path == "/v1" || strings.HasPrefix(r.URL.Path, "/v1/") {
			prefix, branch = host+"/v1", " v1"
		}
		content := prefix + " git https://github.com/octocompose/charts.git" + branch
		_, _ = fmt.Fprintf(w, `<html><head><meta name="octo-import" content=%q></head></html>`, content)
	}))
	t.Cleanup(srv.Close)

	host = srv.Listener.Addr().String()
	return host
}

func TestUserDeploymentVanityBranchPin(t *testing.T) {
	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("INCUS_REMOTE", "")
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")

	chartsRepo, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	testutil.RunGit(t, chartsRepo, "branch", "v1")

	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte(fmt.Sprintf(
		"octoctl:\n  repos:\n    rewrite:\n      github.com/octocompose/charts: %s\n", filepath.ToSlash(chartsRepo))), 0o600))

	cacheDir := t.TempDir()
	workDir := t.TempDir()
	host := branchVanityHost(t)
	destDir := filepath.Join(workDir, "deploy")

	runInit := func(chartRef string, answers string) (string, error) {
		var out bytes.Buffer
		eng := octo.NewEngine(workDir, []string{"octo", "init", chartRef, destDir})
		eng.GlobalConfigPath = globalCfg
		eng.In = strings.NewReader(answers)
		eng.Out = &out
		eng.Err = &bytes.Buffer{}

		return out.String(), initx.UserDeployment(context.Background(), eng, initx.DeployOptions{
			ChartArg:   chartRef,
			DestDir:    destDir,
			ExplicitOp: "podman",
			Format:     "yaml",
			CacheDir:   cacheDir,
			Yes:        true,
		})
	}

	// 1. A /v1 vanity ref pins branch v1, and the pin file carries it.
	_, err := runInit("http://"+host+"/v1/apps/second@v1.0.0/r1", "branch-demo\n\n\n")
	require.NoError(t, err)

	pin, err := git.ReadSourcePin(destDir, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, "v1", pin.Branch)
	require.Equal(t, []string{host + "/v1"}, pin.Aliases)
	require.Len(t, pin.Revision, 40)

	pinDir := filepath.Join(destDir, "octocompose", "sources", "github.com", "octocompose", "charts")
	branchPin, err := os.ReadFile(filepath.Join(pinDir, "branch"))
	require.NoError(t, err)
	require.Equal(t, "v1", strings.TrimSpace(string(branchPin)))
	require.FileExists(t, filepath.Join(pinDir, "aliases"))

	// The canonical spelling stays in compose.yaml; the branch lives in the pin.
	composeYAML, err := os.ReadFile(filepath.Join(destDir, "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(composeYAML), "- chart: github.com/octocompose/charts/apps/second\n")

	// 2. A second chart of the same repo through the same host is fine.
	_, err = runInit("http://"+host+"/v1/apps/second@v1.1.0/r1", "\n\n")
	require.NoError(t, err)

	pin, err = git.ReadSourcePin(destDir, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, "v1", pin.Branch)

	// 3. A ref resolving to another branch of the same repo is refused loudly
	// and leaves the pin alone.
	_, err = runInit("http://"+host+"/apps/second@v1.0.0/r1", "\n\n")
	require.Error(t, err)
	require.Contains(t, err.Error(), "deployment pins github.com/octocompose/charts at branch v1, refusing to re-pin to main: one branch per repo per deployment")

	pin, err = git.ReadSourcePin(destDir, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, "v1", pin.Branch)
}

func TestInitLocalChartAutoVersionAndFailFast(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("INCUS_REMOTE", "")
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")

	repoRoot := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(repoRoot, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(repoRoot, "cue.mod", "module.cue"),
		[]byte("module: \"example.com/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))

	writeChart := func(rel string, img string) {
		dir := filepath.Join(repoRoot, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(dir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "chart.cue"), []byte(`package demo
meta: name: "demo"
services: web: image: "`+img+`"
`), 0o600))
	}
	writeChart("apps/demo/v1.0.0/r1", "docker.io/example/demo:1.0.0")
	writeChart("apps/demo/v1.2.0/r1", "docker.io/example/demo:1.2.0-r1")
	writeChart("apps/demo/v1.2.0/r2", "docker.io/example/demo:1.2.0-r2")

	// 1. Passing the app parent dir picks the latest <semver>/r<N> (v1.2.0/r2).
	workDir := t.TempDir()
	destDir := filepath.Join(workDir, "deploy-parent")
	var out bytes.Buffer
	eng := octo.NewEngine(workDir, nil)
	eng.GlobalConfigPath = ""
	eng.In = strings.NewReader("demo-stack\n")
	eng.Out = &out
	eng.Err = &bytes.Buffer{}

	err := initx.UserDeployment(context.Background(), eng, initx.DeployOptions{
		ChartArg:   filepath.Join(repoRoot, "apps", "demo"),
		DestDir:    destDir,
		ExplicitOp: "podman",
		Format:     "yaml",
		CacheDir:   t.TempDir(),
		Yes:        true,
	})
	require.NoError(t, err)
	composeYAML, err := os.ReadFile(filepath.Join(destDir, "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(composeYAML), filepath.Join(repoRoot, "apps", "demo", "v1.2.0", "r2"))

	// 2. Passing a <semver> dir picks its latest r<N> (r2).
	destSemver := filepath.Join(workDir, "deploy-semver")
	out.Reset()
	eng.In = strings.NewReader("demo-semver\n")
	err = initx.UserDeployment(context.Background(), eng, initx.DeployOptions{
		ChartArg:   filepath.Join(repoRoot, "apps", "demo", "v1.2.0"),
		DestDir:    destSemver,
		ExplicitOp: "podman",
		Format:     "yaml",
		CacheDir:   t.TempDir(),
		Yes:        true,
	})
	require.NoError(t, err)
	composeYAML, err = os.ReadFile(filepath.Join(destSemver, "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(composeYAML), filepath.Join(repoRoot, "apps", "demo", "v1.2.0", "r2"))

	// 3. Empty/invalid local chart dir fails immediately before any prompt or destDir creation.
	emptyDir := t.TempDir()
	destBad := filepath.Join(workDir, "deploy-bad")
	out.Reset()
	eng.In = strings.NewReader("")
	err = initx.UserDeployment(context.Background(), eng, initx.DeployOptions{
		ChartArg: emptyDir,
		DestDir:  destBad,
		CacheDir: t.TempDir(),
	})
	require.Error(t, err)
	require.Empty(t, out.String(), "must fail before prompting")
	_, statErr := os.Stat(destBad)
	require.True(t, os.IsNotExist(statErr), "must not create destDir on invalid chart")
}
