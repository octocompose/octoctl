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

	"github.com/octocompose/octoctl/internal/shared"

	octogit "github.com/octocompose/octo/git"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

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
	testutil.GitIdentity(t)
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

	pin, err := shared.ReadSourcePin(destDir, "github.com/octocompose/charts")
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

	pin, err = shared.ReadSourcePin(destDir, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, "v1", pin.Branch)

	// 3. A ref resolving to another branch of the same repo is refused loudly
	// and leaves the pin alone.
	_, err = runInit("http://"+host+"/apps/second@v1.0.0/r1", "\n\n")
	require.Error(t, err)
	require.Contains(t, err.Error(), "deployment pins github.com/octocompose/charts at branch v1, refusing to re-pin to main: one branch per repo per deployment")

	pin, err = shared.ReadSourcePin(destDir, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, "v1", pin.Branch)
}

func TestInitLocalChartAutoVersionAndFailFast(t *testing.T) {
	testutil.GitIdentity(t)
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

func writeLocalChart(t *testing.T) string {
	t.Helper()
	repoRoot := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(repoRoot, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(repoRoot, "cue.mod", "module.cue"),
		[]byte("module: \"example.com/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	dir := filepath.Join(repoRoot, "apps", "demo", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "chart.cue"), []byte(`package demo
meta: name: "demo"
services: web: image: "docker.io/example/demo:1.0.0"
`), 0o600))
	return filepath.Join(repoRoot, "apps", "demo")
}

func runLocalInit(t *testing.T, chartArg string, destDir string) error {
	t.Helper()
	var out bytes.Buffer
	eng := octo.NewEngine(filepath.Dir(destDir), nil)
	eng.GlobalConfigPath = ""
	eng.In = strings.NewReader("demo-stack\n")
	eng.Out = &out
	eng.Err = &bytes.Buffer{}

	return initx.UserDeployment(context.Background(), eng, initx.DeployOptions{
		ChartArg:   chartArg,
		DestDir:    destDir,
		ExplicitOp: "podman",
		Format:     "yaml",
		CacheDir:   t.TempDir(),
		Yes:        true,
	})
}

func TestInitCreatesSignedGenesisCommit(t *testing.T) {
	pubLine := testutil.GitIdentity(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("INCUS_REMOTE", "")
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")

	chartsRepo, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      example.com/team/charts: "+filepath.ToSlash(chartsRepo)+"\n"), 0o600))

	destDir := filepath.Join(t.TempDir(), "deploy")
	var out bytes.Buffer
	eng := octo.NewEngine(filepath.Dir(destDir), nil)
	eng.GlobalConfigPath = globalCfg
	eng.In = strings.NewReader("demo-stack\n")
	eng.Out = &out
	eng.Err = &bytes.Buffer{}

	err := initx.UserDeployment(context.Background(), eng, initx.DeployOptions{
		ChartArg:   "example.com/team/charts/apps/demo",
		DestDir:    destDir,
		ExplicitOp: "podman",
		Format:     "yaml",
		CacheDir:   t.TempDir(),
		Yes:        true,
	})
	require.NoError(t, err)

	ctx := context.Background()
	res, err := octogit.Verify(ctx, octogit.Config{Dir: destDir}, "", "HEAD")
	require.NoError(t, err)
	pubKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pubLine)) //nolint:dogsled // ssh.ParseAuthorizedKey returns 5 values
	require.NoError(t, err)
	require.Equal(t, ssh.FingerprintSHA256(pubKey), res.Commit.Fingerprint)

	// The invoking human's key is registered as maintainer and signer under
	// one UUID, same person and key material.
	keys, err := octogit.LoadKeys(ctx, octogit.Config{Dir: destDir}, "HEAD")
	require.NoError(t, err)
	require.Len(t, keys, 2)
	require.Equal(t, keys[0].UUID, keys[1].UUID)
	roles := map[string]bool{keys[0].Role: true, keys[1].Role: true}
	require.Equal(t, map[string]bool{"maintainer": true, "signer": true}, roles)

	// Everything init wrote is committed: the working tree is clean and the
	// pins, signing store, and compose file are tracked, not gitignored.
	require.Empty(t, testutil.RunGit(t, destDir, "status", "--porcelain"))
	files := testutil.RunGit(t, destDir, "ls-files")
	require.Contains(t, files, "octocompose/sources/")
	require.Contains(t, files, "signing/maintainer/")
	require.Contains(t, files, "signing/signer/")
	require.Contains(t, files, "compose.yaml")
	require.Contains(t, files, ".gitignore")
}

func TestInitFailsWithoutSigningKey(t *testing.T) {
	emptyCfg := filepath.Join(t.TempDir(), "gitconfig")
	require.NoError(t, os.WriteFile(emptyCfg, nil, 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", emptyCfg)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	destDir := filepath.Join(t.TempDir(), "deploy")
	err := runLocalInit(t, writeLocalChart(t), destDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "user.signingkey")
	require.Contains(t, err.Error(), "git config --global user.signingkey")
	require.NoDirExists(t, destDir)
}

func TestInitGitignoreProtectsPlaintextSecrets(t *testing.T) {
	testutil.GitIdentity(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("INCUS_REMOTE", "")
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")

	destDir := filepath.Join(t.TempDir(), "deploy")
	require.NoError(t, runLocalInit(t, writeLocalChart(t), destDir))

	require.NoError(t, os.MkdirAll(filepath.Join(destDir, "builds"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(destDir, "builds", "rendered.yaml"), []byte("x\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(destDir, "octocompose", "secrets"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(destDir, "octocompose", "secrets", "plain"), []byte("s3cret\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(destDir, "octocompose", "secrets", "enc.age"), []byte("age-encrypted\n"), 0o600))

	status := testutil.RunGit(t, destDir, "status", "--porcelain", "-uall")
	require.Contains(t, status, "octocompose/secrets/enc.age")
	require.NotContains(t, status, "builds/")
	require.NotContains(t, status, "secrets/plain")
}
