package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/testutil"
	"github.com/octocompose/octoctl/internal/trust"
)

// fakeForgeAPI is a minimal GitHub REST API for the endpoints chart push uses:
// repo contents (immutability) and pull requests (create/list).
type fakeForgeAPI struct {
	mu                   sync.Mutex
	merged               bool
	contentsUnauthorized bool
	prs                  []map[string]any
	lastBody             map[string]any
}

func (f *fakeForgeAPI) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()

		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v3/repos/acme/charts/contents/"):
			if f.contentsUnauthorized {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "Bad credentials"})
				return
			}
			if f.merged {
				_ = json.NewEncoder(w).Encode(map[string]any{"type": "dir", "path": "apps/myapp/v1.0.0/r1"})
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/repos/acme/charts/pulls":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.lastBody = body
			for _, pr := range f.prs {
				if pr["head"].(map[string]any)["ref"] == body["head"] {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_ = json.NewEncoder(w).Encode(map[string]any{"message": "A pull request already exists"})
					return
				}
			}
			n := len(f.prs) + 1
			pr := map[string]any{
				"number":   n,
				"title":    body["title"],
				"state":    "open",
				"html_url": "https://forge.test/acme/charts/pull/" + itoa(n),
				"head":     map[string]any{"ref": body["head"], "sha": "cafe"},
				"base":     map[string]any{"ref": body["base"]},
				"user":     map[string]any{"login": "maint"},
			}
			f.prs = append(f.prs, pr)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(pr)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/repos/acme/charts/pulls":
			_ = json.NewEncoder(w).Encode(f.prs)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func itoa(n int) string {
	return strconv.Itoa(n)
}

// setupPushForgeTest scaffolds a charts repo whose origin URL is a fake forge
// host (git insteadOf rewrites transport to a local bare repo), with a fake
// GitHub API behind OCTOCOMPOSE_FORGE_API. Returns the pieces tests need.
func setupPushForgeTest(t *testing.T, api *fakeForgeAPI) (runOcto func(cwd string, args ...string) (string, error), repoDir string, bareOrigin string) {
	t.Helper()

	keysDir := t.TempDir()
	privPath, pubLine := testutil.GenSSHKeyPair(t, keysDir, "maint")

	base := t.TempDir()
	bareOrigin = filepath.Join(base, "origin.git")
	repoDir = filepath.Join(base, "charts")
	require.NoError(t, os.MkdirAll(bareOrigin, 0o750))
	testutil.RunGit(t, bareOrigin, "init", "--bare", "-b", "main")

	srv := httptest.NewServer(api.handler())
	t.Cleanup(srv.Close)

	// No real gh auth in tests; GITHUB_TOKEN is the fallback.
	t.Setenv("GH_CONFIG_DIR", t.TempDir())
	t.Setenv("GITHUB_TOKEN", "test-token")
	t.Setenv("OCTOCOMPOSE_FORGE_TYPE", "github")
	t.Setenv("OCTOCOMPOSE_FORGE_API", srv.URL)

	runOcto = func(cwd string, args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, append([]string{"octo"}, args...))
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), err
	}

	// Scaffold repo; remote URL is the fake forge, rewritten to the bare path
	// for actual git transport.
	_, err := runOcto(base, "chart", "init", "--repo", repoDir)
	require.NoError(t, err)
	testutil.RunGit(t, repoDir, "init", "-b", "main")
	testutil.RunGit(t, repoDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, repoDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, repoDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, repoDir, "config", "user.signingkey", privPath)
	testutil.RunGit(t, repoDir, "remote", "add", "origin", "https://forge.test/acme/charts.git")
	testutil.RunGit(t, repoDir, "config", "url."+bareOrigin+".insteadOf", "https://forge.test/acme/charts.git")
	require.NoError(t, trust.WriteSigner(filepath.Join(repoDir, "signers"), "maint/key1.pub", pubLine))
	testutil.RunGit(t, repoDir, "add", "cue.mod", "signers")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "chore: bootstrap repo")
	testutil.RunGit(t, repoDir, "push", "-u", "origin", "main")

	return runOcto, repoDir, bareOrigin
}

// TestChartPushOpensPR drives chart push against a file:// bare origin whose
// remote URL is a fake forge host (git insteadOf rewrites transport to the
// local path), with a fake GitHub API behind OCTOCOMPOSE_FORGE_API.
func TestChartPushOpensPR(t *testing.T) {
	api := &fakeForgeAPI{}
	runOcto, repoDir, bareOrigin := setupPushForgeTest(t, api)

	v1r1 := filepath.Join(repoDir, "apps", "myapp", "v1.0.0", "r1")
	_, err := runOcto(repoDir, "chart", "init", v1r1)
	require.NoError(t, err)

	// Dry-run: validates via the forge contents API but creates nothing.
	out, err := runOcto(repoDir, "chart", "push", "--dry-run", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "dry-run ok")
	require.Empty(t, api.prs)

	// Real push: publish branch on origin + PR #1 opened via the fake API.
	out, err = runOcto(repoDir, "chart", "push", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "opened PR #1: https://forge.test/acme/charts/pull/1 (apps/myapp/v1.0.0/r1 -> main)")
	require.Equal(t, "octo/apps/myapp/v1.0.0/r1", api.lastBody["head"])
	require.Equal(t, "main", api.lastBody["base"])
	require.Equal(t, "chore(charts): publish apps/myapp/v1.0.0/r1", api.lastBody["title"])

	publishRef := "refs/heads/octo/apps/myapp/v1.0.0/r1"
	require.NotEmpty(t, testutil.RunGit(t, bareOrigin, "rev-parse", "--verify", publishRef))
	// Default branch untouched.
	require.NotContains(t, testutil.RunGit(t, bareOrigin, "ls-tree", "--name-only", "refs/heads/main", "apps"), "myapp")

	// Re-push is idempotent: create 422s, the existing open PR is reported.
	out, err = runOcto(repoDir, "chart", "push", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "opened PR #1: https://forge.test/acme/charts/pull/1")
	require.Len(t, api.prs, 1)

	// Once the version lands on the base branch, the forge contents check
	// rejects the push with errAlreadyPublished.
	api.mu.Lock()
	api.merged = true
	api.mu.Unlock()
	_, err = runOcto(repoDir, "chart", "push", v1r1)
	require.ErrorIs(t, err, errAlreadyPublished)
}

// TestChartPushForgeCheckFallsBackToGit covers CI runners where the forge API
// token is missing or rejected: the read-only immutability check falls back
// to git fetch + ls-tree, and the push + PR still succeed.
func TestChartPushForgeCheckFallsBackToGit(t *testing.T) {
	api := &fakeForgeAPI{contentsUnauthorized: true}
	runOcto, repoDir, _ := setupPushForgeTest(t, api)

	v1r1 := filepath.Join(repoDir, "apps", "myapp", "v1.0.0", "r1")
	_, err := runOcto(repoDir, "chart", "init", v1r1)
	require.NoError(t, err)

	out, err := runOcto(repoDir, "chart", "push", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "opened PR #1: https://forge.test/acme/charts/pull/1")
}

// TestChartPushDeleteLocalPrompt covers the post-push prompt: answering y
// deletes the local version dir (and empty parents), n keeps it, and piped
// stdin never prompts.
func TestChartPushDeleteLocalPrompt(t *testing.T) {
	api := &fakeForgeAPI{}
	runOcto, repoDir, _ := setupPushForgeTest(t, api)

	runOctoWithStdin := func(stdin string, args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(repoDir, append([]string{"octo"}, args...))
		eng.GlobalConfigPath = ""
		eng.In = strings.NewReader(stdin)
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), err
	}

	v1r1 := filepath.Join(repoDir, "apps", "myapp", "v1.0.0", "r1")
	_, err := runOcto(repoDir, "chart", "init", v1r1)
	require.NoError(t, err)

	// "y" deletes the local version dir (git keeps it on the publish branch).
	out, err := runOctoWithStdin("y\n", "chart", "push", v1r1)
	require.NoError(t, err)
	require.Contains(t, out, "opened PR #1")
	require.Contains(t, out, "deleted local apps/myapp/v1.0.0/r1")
	require.NoDirExists(t, v1r1)
	require.DirExists(t, repoDir)

	// "n" keeps everything.
	v1r1b := filepath.Join(repoDir, "apps", "myapp", "v1.0.0", "r1")
	_, err = runOcto(repoDir, "chart", "init", v1r1b)
	require.NoError(t, err)
	out, err = runOctoWithStdin("n\n", "chart", "push", v1r1b)
	require.NoError(t, err)
	require.Contains(t, out, "kept local apps/myapp/v1.0.0/r1")
	require.DirExists(t, v1r1b)

	// Piped stdin (*os.File, not a char device) never prompts and keeps the chart.
	v1r1c := filepath.Join(repoDir, "apps", "myapp", "v1.0.1", "r1")
	_, err = runOcto(repoDir, "chart", "init", v1r1c)
	require.NoError(t, err)
	pr, pw, pipeErr := os.Pipe()
	require.NoError(t, pipeErr)
	var outBuf bytes.Buffer
	eng := octo.NewEngine(repoDir, []string{"octo", "chart", "push", v1r1c})
	eng.GlobalConfigPath = ""
	eng.In = pr
	eng.Out = &outBuf
	eng.Err = &outBuf
	pushErr := run(context.Background(), eng)
	require.NoError(t, pushErr)
	require.NoError(t, pw.Close())
	require.NoError(t, pr.Close())
	require.NotContains(t, outBuf.String(), "Delete local chart")
	require.DirExists(t, v1r1c)
}
