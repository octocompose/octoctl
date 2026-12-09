package forge_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	forges "github.com/git-pkgs/forge"
	forgegithub "github.com/git-pkgs/forge/github"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/forge"
)

// newGitHubTarget points a forge Target at a fake GitHub API server. The
// github backend with a custom base URL talks to <server>/api/v3/...
func newGitHubTarget(t *testing.T, handler http.Handler) (*forge.Target, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return forge.NewTarget("github.com", "octo", "charts", forgegithub.NewWithBase(srv.URL, "test-token", nil)), srv
}

func TestOpenPRCreates(t *testing.T) {
	var gotBody map[string]any
	var gotAuth string
	target, _ := newGitHubTarget(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/v3/repos/octo/charts/pulls", r.URL.Path)
		require.Equal(t, http.MethodPost, r.Method)
		gotAuth = r.Header.Get("Authorization")
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &gotBody))

		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number":   7,
			"title":    gotBody["title"],
			"state":    "open",
			"html_url": "https://github.com/octo/charts/pull/7",
			"head":     map[string]any{"ref": "octo/publish/apps/myapp/v1.0.0/r1", "sha": "abc123"},
			"base":     map[string]any{"ref": "main"},
			"user":     map[string]any{"login": "maint"},
		})
	}))

	pr, err := target.OpenPR(context.Background(), "octo/publish/apps/myapp/v1.0.0/r1", "main", "chore(charts): publish apps/myapp/v1.0.0/r1", "body", false)
	require.NoError(t, err)
	require.Equal(t, "Bearer test-token", gotAuth)
	require.Equal(t, "chore(charts): publish apps/myapp/v1.0.0/r1", gotBody["title"])
	require.Equal(t, "octo/publish/apps/myapp/v1.0.0/r1", gotBody["head"])
	require.Equal(t, "main", gotBody["base"])
	require.Equal(t, 7, pr.Number)
	require.Equal(t, "https://github.com/octo/charts/pull/7", pr.HTMLURL)
	require.Equal(t, "main", pr.BaseRef)
	require.Equal(t, "abc123", pr.HeadSHA)
	require.Equal(t, "maint", pr.AuthorLogin)
	require.Equal(t, "open", pr.State)
}

func TestOpenPRReturnsExistingOnConflict(t *testing.T) {
	target, _ := newGitHubTarget(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/repos/octo/charts/pulls":
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "A pull request already exists"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/repos/octo/charts/pulls":
			require.Equal(t, "open", r.URL.Query().Get("state"))
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"number":   3,
				"state":    "open",
				"html_url": "https://github.com/octo/charts/pull/3",
				"head":     map[string]any{"ref": "octo/publish/apps/myapp/v1.0.0/r1"},
				"base":     map[string]any{"ref": "main"},
			}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	pr, err := target.OpenPR(context.Background(), "octo/publish/apps/myapp/v1.0.0/r1", "main", "t", "b", false)
	require.NoError(t, err)
	require.Equal(t, 3, pr.Number)
	require.Equal(t, "https://github.com/octo/charts/pull/3", pr.HTMLURL)
}

func TestOpenPRNotFoundMentionsPermissions(t *testing.T) {
	target, _ := newGitHubTarget(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/repos/octo/charts/pulls":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/repos/octo/charts/pulls":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	_, err := target.OpenPR(context.Background(), "octo/apps/myapp/v1.0.0/r1", "main", "t", "b", false)
	require.Error(t, err)
	require.ErrorIs(t, err, forges.ErrNotFound)
	require.Contains(t, err.Error(), "write access")
	require.Contains(t, err.Error(), "main")
}

func TestOpenPRBadCredentialsNamesTokenSource(t *testing.T) {
	target, _ := newGitHubTarget(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/repos/octo/charts/pulls":
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Bad credentials"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/repos/octo/charts/pulls":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	target.TokenSource = "gh auth token"

	_, err := target.OpenPR(context.Background(), "octo/apps/myapp/v1.0.0/r1", "main", "t", "b", false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "401")
	require.Contains(t, err.Error(), "gh auth token")
	require.NotContains(t, err.Error(), "test-token")
}

func TestGetPR(t *testing.T) {
	target, _ := newGitHubTarget(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/v3/repos/octo/charts/pulls/5", r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number":   5,
			"title":    "publish thing",
			"state":    "open",
			"draft":    true,
			"merged":   false,
			"html_url": "https://github.com/octo/charts/pull/5",
			"head":     map[string]any{"ref": "octo/publish/x", "sha": "deadbeef"},
			"base":     map[string]any{"ref": "main"},
			"user":     map[string]any{"login": "dev"},
		})
	}))

	pr, err := target.GetPR(context.Background(), 5)
	require.NoError(t, err)
	require.Equal(t, 5, pr.Number)
	require.Equal(t, "publish thing", pr.Title)
	require.True(t, pr.Draft)
	require.False(t, pr.Merged)
	require.Equal(t, "main", pr.BaseRef)
	require.Equal(t, "deadbeef", pr.HeadSHA)
	require.Equal(t, "dev", pr.AuthorLogin)
}

func TestPathExistsOnBranch(t *testing.T) {
	target, _ := newGitHubTarget(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/v3/repos/octo/charts/contents/apps/myapp/v1.0.0/r1", r.URL.Path)
		require.Equal(t, "main", r.URL.Query().Get("ref"))
		if r.URL.Query().Get("ref") == "main" {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "r1", "path": "apps/myapp/v1.0.0/r1", "type": "dir"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))

	exists, err := target.PathExistsOnBranch(context.Background(), "main", "apps/myapp/v1.0.0/r1")
	require.NoError(t, err)
	require.True(t, exists)

	target2, _ := newGitHubTarget(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
	}))
	exists, err = target2.PathExistsOnBranch(context.Background(), "main", "apps/other/v9.9.9/r9")
	require.NoError(t, err)
	require.False(t, exists)
}

func TestResolveFileRemoteIsNoForge(t *testing.T) {
	_, err := forge.Resolve(context.Background(), "/tmp/some/origin.git", forge.ResolveOpts{RequireAuth: true})
	require.ErrorIs(t, err, forge.ErrNoForge)
}

func TestResolveUnknownHostWithTypeEnv(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_FORGE_TYPE", "github")
	t.Setenv("OCTOCOMPOSE_FORGE_API", "https://ghes.example.com")
	t.Setenv("GITHUB_TOKEN", "ghes-token")

	target, err := forge.Resolve(context.Background(), "https://ghes.example.com/acme/charts.git", forge.ResolveOpts{RequireAuth: true})
	require.NoError(t, err)
	require.Equal(t, "ghes.example.com", target.Host)
	require.Equal(t, "acme", target.Owner)
	require.Equal(t, "charts", target.Repo)
	require.NotNil(t, target.Forge)
}

func TestResolveUnknownHostNoAuth(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_FORGE_TYPE", "gitea")
	t.Setenv("OCTOCOMPOSE_FORGE_API", "https://gitea.example.com")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("OCTOCOMPOSE_FORGE_TOKEN", "")
	t.Setenv("GITEA_TOKEN", "")
	t.Setenv("FORGEJO_TOKEN", "")

	_, err := forge.Resolve(context.Background(), "https://gitea.example.com/acme/charts.git", forge.ResolveOpts{RequireAuth: true})
	require.ErrorIs(t, err, forge.ErrNoAuth)

	// Without RequireAuth an unauthenticated backend is built for public reads.
	target, err := forge.Resolve(context.Background(), "https://gitea.example.com/acme/charts.git", forge.ResolveOpts{RequireAuth: false})
	require.NoError(t, err)
	require.NotNil(t, target.Forge)
}

func TestResolveTokenPrecedence(t *testing.T) {
	// Fake gh on PATH that answers `gh auth token`.
	binDir := t.TempDir()
	ghScript := "#!/bin/sh\necho gh-stored-token\n"
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "gh"), []byte(ghScript), 0o755))
	t.Setenv("PATH", binDir)
	t.Setenv("GITHUB_TOKEN", "env-github-token")
	t.Setenv("OCTOCOMPOSE_FORGE_TOKEN", "forge-token")
	t.Setenv("GITLAB_TOKEN", "gitlab-token")

	// gh first.
	tok, src := forge.ResolveToken(context.Background(), "github.com", "github")
	require.Equal(t, "gh-stored-token", tok)
	require.Equal(t, "gh auth token", src)
	// GITHUB_TOKEN second for GitHub hosts.
	t.Setenv("PATH", t.TempDir()) // no gh
	tok, src = forge.ResolveToken(context.Background(), "github.com", "github")
	require.Equal(t, "env-github-token", tok)
	require.Equal(t, "GITHUB_TOKEN", src)
	// OCTOCOMPOSE_FORGE_TOKEN before provider-specific tokens.
	tok, src = forge.ResolveToken(context.Background(), "gitlab.example.com", "gitlab")
	require.Equal(t, "forge-token", tok)
	require.Equal(t, "OCTOCOMPOSE_FORGE_TOKEN", src)
	// Provider-specific token last.
	t.Setenv("OCTOCOMPOSE_FORGE_TOKEN", "")
	tok, src = forge.ResolveToken(context.Background(), "gitlab.example.com", "gitlab")
	require.Equal(t, "gitlab-token", tok)
	require.Equal(t, "GITLAB_TOKEN", src)
}

func TestResolveTokenNoSources(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", "OCTOCOMPOSE_FORGE_TOKEN", "GITLAB_TOKEN", "GITEA_TOKEN", "FORGEJO_TOKEN", "BITBUCKET_TOKEN"} {
		t.Setenv(k, "")
	}
	tok, src := forge.ResolveToken(context.Background(), "github.com", "github")
	require.Empty(t, tok)
	require.Empty(t, src)
	require.True(t, errors.Is(forge.ErrNoAuth, forge.ErrNoAuth))
}
