package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/testutil"
)

// setupVersionForgeTest scaffolds a charts repo (apps/demo/v1.0.0/r1) whose
// origin URL is a fake forge host (git insteadOf rewrites transport to a bare
// path), with a fake GitHub API behind OCTOCOMPOSE_FORGE_API serving prs.
func setupVersionForgeTest(t *testing.T, prs []map[string]any) (runOcto func(cwd string, stdin string, args ...string) (string, error), repoDir string) {
	t.Helper()

	// octogit.ConfigValue reads the process git config directly, so isolate it
	// with a fixture identity; otherwise these tests read the developer's real
	// user.signingkey and fail when that key file is absent.
	testutil.GitIdentity(t)

	base := t.TempDir()
	bareOrigin := filepath.Join(base, "origin.git")
	repoDir = filepath.Join(base, "charts")
	require.NoError(t, os.MkdirAll(bareOrigin, 0o750))
	testutil.RunGit(t, bareOrigin, "init", "--bare", "-b", "main")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v3/repos/acme/charts/pulls" {
			_ = json.NewEncoder(w).Encode(prs)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	t.Setenv("GH_CONFIG_DIR", t.TempDir())
	t.Setenv("GITHUB_TOKEN", "test-token")
	t.Setenv("OCTOCOMPOSE_FORGE_TYPE", "github")
	t.Setenv("OCTOCOMPOSE_FORGE_API", srv.URL)

	runOcto = func(cwd string, stdin string, args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, append([]string{"octo"}, args...))
		eng.GlobalConfigPath = ""
		eng.In = strings.NewReader(stdin)
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), err
	}

	// Scaffold the repo root and a self-contained demo chart via chart init.
	_, err := runOcto(base, "", "chart", "init", "--repo", repoDir)
	require.NoError(t, err)
	v1r1 := filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r1")
	_, err = runOcto(repoDir, "", "chart", "init", v1r1)
	require.NoError(t, err)

	testutil.RunGit(t, repoDir, "init", "-b", "main")
	testutil.RunGit(t, repoDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, repoDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, repoDir, "remote", "add", "origin", "https://forge.test/acme/charts.git")
	testutil.RunGit(t, repoDir, "config", "url."+bareOrigin+".insteadOf", "https://forge.test/acme/charts.git")
	testutil.RunGit(t, repoDir, "add", "cue.mod", "apps")
	testutil.RunGit(t, repoDir, "commit", "--no-gpg-sign", "-m", "chore: bootstrap repo")
	testutil.RunGit(t, repoDir, "push", "-u", "origin", "main")

	return runOcto, repoDir
}

func TestChartVersionSmartFindingsAndPrompts(t *testing.T) {
	prs := []map[string]any{{
		"number":   12,
		"title":    "chore(charts): publish apps/demo/v1.0.1/r1",
		"state":    "open",
		"html_url": "https://forge.test/acme/charts/pull/12",
		"head":     map[string]any{"ref": "octo/apps/demo/v1.0.1/r1", "sha": "abc"},
		"base":     map[string]any{"ref": "main"},
		"user":     map[string]any{"login": "maint"},
	}}
	runOcto, repoDir := setupVersionForgeTest(t, prs)

	fromDir := filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r1")

	// Uncommitted change under apps/demo so the local-changes finding is non-empty.
	require.NoError(t, os.WriteFile(filepath.Join(fromDir, "extra.txt"), []byte("hi\n"), 0o600))

	out, err := runOcto(repoDir, "v1.0.1\nr1\n", "chart", "version", fromDir)
	require.NoError(t, err)
	require.Contains(t, out, "open PRs for apps/demo: #12")
	require.Contains(t, out, "octo/apps/demo/v1.0.1/r1")
	require.Contains(t, out, "local changes under apps/demo:")
	require.Contains(t, out, "extra.txt")
	require.Contains(t, out, "New version (semver) [v1.0.0]:")
	require.Contains(t, out, "New revision [r2]:")
	require.FileExists(t, filepath.Join(repoDir, "apps", "demo", "v1.0.1", "r1", "chart.cue"))
}

func TestChartVersionSmartNoForgeContinues(t *testing.T) {
	// No forge env: ResolveForge fails on the file-like URL, note is printed.
	runOcto, repoDir := setupVersionForgeTest(t, nil)
	t.Setenv("OCTOCOMPOSE_FORGE_TYPE", "")
	t.Setenv("OCTOCOMPOSE_FORGE_API", "")

	fromDir := filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r1")
	out, err := runOcto(repoDir, "\n\n", "chart", "version", fromDir)
	require.NoError(t, err)
	require.Contains(t, out, "open PRs for apps/demo: unknown")
	require.Contains(t, out, "local changes under apps/demo: none")
	// Defaults used on blank answers: same semver, r<N+1>.
	require.FileExists(t, filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r2", "chart.cue"))
}

func TestChartVersionExplicitArgNoPrompts(t *testing.T) {
	runOcto, repoDir := setupVersionForgeTest(t, nil)

	fromDir := filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r1")
	out, err := runOcto(repoDir, "", "chart", "version", fromDir, "r3")
	require.NoError(t, err)
	require.NotContains(t, out, "open PRs for")
	require.NotContains(t, out, "New version")
	require.FileExists(t, filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r3", "chart.cue"))
}

func TestChartVersionUpstreamTagSetsDefault(t *testing.T) {
	// Fake OCI registry serving a newer semver tag than the chart's v1.0.0.
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v2/library/demo/tags/list", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "library/demo", "tags": []string{"latest", "v1.9.0", "v2.0.0"}})
	}))
	t.Cleanup(regSrv.Close)

	runOcto, repoDir := setupVersionForgeTest(t, nil)

	// Point the chart's main image at the fake registry.
	fromDir := filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r1")
	services := "package demo\n\nservices: {\n\tapp: {\n\t\timage:   *\"" + regSrv.Listener.Addr().String() + "/library/demo:v1.0.0\" | string\n\t\trestart: *\"always\" | string\n\t\tports:   [\"\\\\(values.port):80\"]\n\t}\n}\n"
	require.NoError(t, os.WriteFile(filepath.Join(fromDir, "services.cue"), []byte(services), 0o600))

	// Blank answers accept the defaults, which must come from the upstream tag.
	out, err := runOcto(repoDir, "\n\n", "chart", "version", fromDir)
	require.NoError(t, err)
	require.Contains(t, out, "upstream image tag: v2.0.0")
	require.Contains(t, out, "New version (semver) [v2.0.0]:")
	require.Contains(t, out, "New revision [r1]:")
	require.FileExists(t, filepath.Join(repoDir, "apps", "demo", "v2.0.0", "r1", "chart.cue"))
}

func TestChartVersionPipedStdinUsesDefaults(t *testing.T) {
	runOcto, repoDir := setupVersionForgeTest(t, nil)

	// Drive the command with a real pipe (not a char device) so the
	// non-interactive path is taken without prompting.
	r, w, err := os.Pipe()
	require.NoError(t, err)
	require.NoError(t, w.Close())

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(repoDir, []string{"octo", "chart", "version", filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r1")})
	eng.GlobalConfigPath = ""
	eng.In = r
	eng.Out = &out
	eng.Err = &errBuf
	require.NoError(t, run(context.Background(), eng))
	require.Contains(t, out.String(), "using defaults: v1.0.0/r2")
	require.NotContains(t, out.String(), "New version (semver)")
	require.FileExists(t, filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r2", "chart.cue"))
	_ = runOcto
}

func TestChartVersionShorthandArgSuffixes(t *testing.T) {
	runOcto, repoDir := setupVersionForgeTest(t, nil)

	fromDir := filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r1")
	out, err := runOcto(repoDir, "", "chart", "version", fromDir, "v2.20")
	require.NoError(t, err)
	require.Contains(t, out, "created chart version v2.20.0/r1")

	dest := filepath.Join(repoDir, "apps", "demo", "v2.20.0", "r1", "chart.cue")
	require.FileExists(t, dest)
	data, err := os.ReadFile(dest)
	require.NoError(t, err)
	require.Contains(t, string(data), `appVersion:  "2.20.0"`)
	require.NoDirExists(t, filepath.Join(repoDir, "apps", "demo", "v2.20"))
}

func TestChartVersionInteractiveShorthandSuffixes(t *testing.T) {
	runOcto, repoDir := setupVersionForgeTest(t, nil)

	fromDir := filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r1")
	out, err := runOcto(repoDir, "v1.1\nr1\n", "chart", "version", fromDir)
	require.NoError(t, err)
	require.Contains(t, out, "created chart version v1.1.0/r1")
	require.FileExists(t, filepath.Join(repoDir, "apps", "demo", "v1.1.0", "r1", "chart.cue"))
}

func TestChartVersionUpstreamShorthandTagSetsCanonicalDefault(t *testing.T) {
	// Fake OCI registry serving a shorthand semver tag newer than v1.0.0.
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v2/library/demo/tags/list", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "library/demo", "tags": []string{"latest", "v2.1"}})
	}))
	t.Cleanup(regSrv.Close)

	runOcto, repoDir := setupVersionForgeTest(t, nil)

	fromDir := filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r1")
	services := "package demo\n\nservices: {\n\tapp: {\n\t\timage:   *\"" + regSrv.Listener.Addr().String() + "/library/demo:v1.0.0\" | string\n\t\trestart: *\"always\" | string\n\t\tports:   [\"\\\\(values.port):80\"]\n\t}\n}\n"
	require.NoError(t, os.WriteFile(filepath.Join(fromDir, "services.cue"), []byte(services), 0o600))

	out, err := runOcto(repoDir, "\n\n", "chart", "version", fromDir)
	require.NoError(t, err)
	require.Contains(t, out, "upstream image tag: v2.1")
	require.Contains(t, out, "New version (semver) [v2.1.0]:")
	require.FileExists(t, filepath.Join(repoDir, "apps", "demo", "v2.1.0", "r1", "chart.cue"))
	require.NoDirExists(t, filepath.Join(repoDir, "apps", "demo", "v2.1"))
}
