package main

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/publish"
	"github.com/octocompose/octoctl/internal/testutil"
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
				// GitHub answers a directory with a listing, not an object.
				_ = json.NewEncoder(w).Encode([]map[string]any{{"type": "file", "name": "chart.cue", "path": "apps/myapp/v1.0.0/r1/chart.cue"}})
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
				"body":     body["body"],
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

	testutil.GitIdentity(t)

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
	testutil.WriteDualSigningKey(t, repoDir, pubLine)
	testutil.RunGit(t, repoDir, "add", "cue.mod", "signing")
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

	// Somebody else changed the branch: refuse until it was fetched.
	otherSHA := commitAsOther(t, bareOrigin, "octo/apps/myapp/v1.0.0/r1")
	_, err = runOcto(repoDir, "chart", "push", v1r1)
	require.ErrorIs(t, err, octogit.ErrLeaseRejected)
	require.ErrorContains(t, err, "git fetch origin")
	require.Equal(t, otherSHA, testutil.RunGit(t, bareOrigin, "rev-parse", publishRef))
	testutil.RunGit(t, repoDir, "fetch", "-q", "origin")
	_, err = runOcto(repoDir, "chart", "push", v1r1)
	require.NoError(t, err)

	// Once the version lands on the base branch, the forge contents check
	// rejects the push with publish.ErrAlreadyPublished.
	api.mu.Lock()
	api.merged = true
	api.mu.Unlock()
	_, err = runOcto(repoDir, "chart", "push", v1r1)
	require.ErrorIs(t, err, publish.ErrAlreadyPublished)
}

// commitAsOther adds a commit to branch on origin from another clone and
// returns its SHA.
func commitAsOther(t *testing.T, bareOrigin string, branch string) string {
	t.Helper()
	other := filepath.Join(t.TempDir(), "other")
	testutil.RunGit(t, bareOrigin, "clone", "-q", "-b", branch, bareOrigin, other)
	testutil.RunGit(t, other, "-c", "user.name=Other", "-c", "user.email=other@example.com", "-c", "commit.gpgsign=false",
		"commit", "-q", "--allow-empty", "-m", "review fix")
	testutil.RunGit(t, other, "push", "-q", "origin", "HEAD")
	return testutil.RunGit(t, other, "rev-parse", "HEAD")
}

// TestChartPushKeepsForeignCommits covers both paths that fetch before the
// push: the partitioned push, and a single version without a working forge API.
func TestChartPushKeepsForeignCommits(t *testing.T) {
	const branch = "octo/apps/alpha/v1.0.0/r2"
	for name, tc := range map[string]struct {
		api *fakeForgeAPI
		dir string
	}{
		"partitioned":                {&fakeForgeAPI{}, "."},
		"single, forge API rejected": {&fakeForgeAPI{contentsUnauthorized: true}, "apps/alpha/v1.0.0/r2"},
	} {
		t.Run(name, func(t *testing.T) {
			runOcto, repoDir, bareOrigin := setupMonorepoForgeTest(t, tc.api)
			r2 := filepath.Join(repoDir, "apps", "alpha", "v1.0.0", "r2")
			_, err := runOcto(repoDir, "chart", "copy", filepath.Join(repoDir, "apps", "alpha", "v1.0.0", "r1"), "r2")
			require.NoError(t, err)
			dir := filepath.Join(repoDir, filepath.FromSlash(tc.dir))

			_, err = runOcto(repoDir, "chart", "push", dir)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(r2, "extra.txt"), []byte("fix\n"), 0o600))
			_, err = runOcto(repoDir, "chart", "push", dir)
			require.NoError(t, err, "pushing an own fix again")
			require.Equal(t, "fix", testutil.RunGit(t, bareOrigin, "show", branch+":apps/alpha/v1.0.0/r2/extra.txt"))

			foreign := commitAsOther(t, bareOrigin, branch)
			_, err = runOcto(repoDir, "chart", "push", dir)
			require.ErrorIs(t, err, octogit.ErrLeaseRejected)
			require.ErrorContains(t, err, "git fetch origin")
			require.Equal(t, foreign, testutil.RunGit(t, bareOrigin, "rev-parse", branch))
		})
	}
}

// TestChartPushBaseMissingOnRemote keeps both behaviors: a single version is
// pushed, the partitioned push has nothing to compare with.
func TestChartPushBaseMissingOnRemote(t *testing.T) {
	runOcto, repoDir, _ := setupMonorepoForgeTest(t, &fakeForgeAPI{contentsUnauthorized: true})
	_, err := runOcto(repoDir, "chart", "copy", filepath.Join(repoDir, "apps", "alpha", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)

	_, err = runOcto(repoDir, "chart", "push", "--base", "nope", repoDir)
	require.ErrorContains(t, err, "missing on the remote")
	_, err = runOcto(repoDir, "chart", "push", "--base", "nope", filepath.Join(repoDir, "apps", "alpha", "v1.0.0", "r2"))
	require.NoError(t, err)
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

// setupMonorepoForgeTest scaffolds a charts monorepo with two apps
// (alpha, beta at v1.0.0/r1), a library/, and signers/, wired to a bare origin
// behind a fake forge API like setupPushForgeTest.
func setupMonorepoForgeTest(t *testing.T, api *fakeForgeAPI) (runOcto func(cwd string, args ...string) (string, error), repoDir string, bareOrigin string) {
	t.Helper()

	testutil.GitIdentity(t)

	keysDir := t.TempDir()
	privPath, pubLine := testutil.GenSSHKeyPair(t, keysDir, "maint")

	base := t.TempDir()
	bareOrigin = filepath.Join(base, "origin.git")
	repoDir = filepath.Join(base, "charts")
	require.NoError(t, os.MkdirAll(bareOrigin, 0o750))
	testutil.RunGit(t, bareOrigin, "init", "--bare", "-b", "main")

	srv := httptest.NewServer(api.handler())
	t.Cleanup(srv.Close)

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

	_, err := runOcto(base, "chart", "init", "--repo", repoDir)
	require.NoError(t, err)
	for _, app := range []string{"alpha", "beta"} {
		_, err = runOcto(repoDir, "chart", "init", filepath.Join(repoDir, "apps", app, "v1.0.0", "r1"))
		require.NoError(t, err)
	}

	testutil.RunGit(t, repoDir, "init", "-b", "main")
	testutil.RunGit(t, repoDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, repoDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, repoDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, repoDir, "config", "user.signingkey", privPath)
	testutil.RunGit(t, repoDir, "remote", "add", "origin", "https://forge.test/acme/charts.git")
	testutil.RunGit(t, repoDir, "config", "url."+bareOrigin+".insteadOf", "https://forge.test/acme/charts.git")
	testutil.WriteDualSigningKey(t, repoDir, pubLine)
	testutil.RunGit(t, repoDir, "add", "cue.mod", "signing", "apps")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "chore: bootstrap repo")
	testutil.RunGit(t, repoDir, "push", "-u", "origin", "main")

	return runOcto, repoDir, bareOrigin
}

// TestChartPushMonorepo partitions pending changes into a repo-wide PR plus
// one PR per changed app, with the dependency notice referencing the global PR.
func TestChartPushMonorepo(t *testing.T) {
	api := &fakeForgeAPI{}
	runOcto, repoDir, bareOrigin := setupMonorepoForgeTest(t, api)

	// Pending changes: library (global), new revisions of alpha and beta.
	require.NoError(t, os.MkdirAll(filepath.Join(repoDir, "packages", "library"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "packages", "library", "util.cue"), []byte("package library\n\nutil: 1\n"), 0o600))
	_, err := runOcto(repoDir, "chart", "copy", filepath.Join(repoDir, "apps", "alpha", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	_, err = runOcto(repoDir, "chart", "copy", filepath.Join(repoDir, "apps", "beta", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)

	// Dry-run reports the partition without pushing.
	out, err := runOcto(repoDir, "chart", "push", "--dry-run", repoDir)
	require.NoError(t, err)
	require.Contains(t, out, "bucket global:")
	require.Contains(t, out, "bucket app:alpha:")
	require.Contains(t, out, "bucket app:beta:")
	require.Contains(t, out, "dry-run ok")
	require.Empty(t, api.prs)

	// Real run: global first, then apps; app PR bodies reference the global PR.
	out, err = runOcto(repoDir, "chart", "push", repoDir)
	require.NoError(t, err)
	require.Contains(t, out, "opened PR #1")
	require.Contains(t, out, "opened PR #2")
	require.Contains(t, out, "opened PR #3")
	require.Len(t, api.prs, 3)

	// Branches: one random repo-wide, one per app in full-version form.
	globalBranch := ""
	appBranches := map[string]string{}
	for _, pr := range api.prs {
		head := pr["head"].(map[string]any)["ref"].(string)
		switch head {
		case "octo/apps/alpha/v1.0.0/r2":
			appBranches["alpha"] = head
		case "octo/apps/beta/v1.0.0/r2":
			appBranches["beta"] = head
		default:
			globalBranch = head
		}
	}
	require.Regexp(t, `^octo/[0-9a-f]{8}$`, globalBranch)
	require.Equal(t, "octo/apps/alpha/v1.0.0/r2", appBranches["alpha"])
	require.Equal(t, "octo/apps/beta/v1.0.0/r2", appBranches["beta"])
	allBranches := append([]string{globalBranch}, slices.Collect(maps.Values(appBranches))...)
	for _, br := range allBranches {
		require.NotEmpty(t, testutil.RunGit(t, bareOrigin, "rev-parse", "--verify", "refs/heads/"+br))
	}

	// The global PR contains only non-app paths; app PRs carry the notice.
	prByHead := map[string]map[string]any{}
	for _, pr := range api.prs {
		prByHead[pr["head"].(map[string]any)["ref"].(string)] = pr
	}
	require.Contains(t, prByHead[globalBranch]["body"], "library/util.cue")
	require.NotContains(t, prByHead[globalBranch]["body"], "apps/")
	alphaBody := prByHead[appBranches["alpha"]]["body"].(string)
	require.Contains(t, alphaBody, "apps/alpha/v1.0.0/r2")
	require.Contains(t, alphaBody, "depend on #1")
	betaBody := prByHead[appBranches["beta"]]["body"].(string)
	require.Contains(t, betaBody, "apps/beta/v1.0.0/r2")
	require.Contains(t, betaBody, "depend on #1")

	// Commits on the publish branches carry an SSH signature header.
	for _, br := range allBranches {
		raw := testutil.RunGit(t, bareOrigin, "cat-file", "commit", "refs/heads/"+br)
		require.Contains(t, raw, "gpgsig ")
		require.Contains(t, raw, "BEGIN SSH SIGNATURE")
	}
}

// TestChartPushMonorepoNoGlobalChanges covers the case where only app dirs
// changed: app PR bodies get no dependency notice.
func TestChartPushMonorepoNoGlobalChanges(t *testing.T) {
	api := &fakeForgeAPI{}
	runOcto, repoDir, _ := setupMonorepoForgeTest(t, api)

	_, err := runOcto(repoDir, "chart", "copy", filepath.Join(repoDir, "apps", "alpha", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)

	out, err := runOcto(repoDir, "chart", "push", repoDir)
	require.NoError(t, err)
	require.Contains(t, out, "bucket app:alpha:")
	require.NotContains(t, out, "bucket global:")
	require.Len(t, api.prs, 1)
	require.NotContains(t, api.prs[0]["body"], "depend on")
}

// TestChartPushMonorepoRejectsPublishedVersion covers immutability: an app
// version dir already on the remote base is rejected before any branch exists.
func TestChartPushMonorepoRejectsPublishedVersion(t *testing.T) {
	api := &fakeForgeAPI{}
	runOcto, repoDir, bareOrigin := setupMonorepoForgeTest(t, api)

	// Publish alpha v1.0.0/r2 first via the single-dir flow.
	_, err := runOcto(repoDir, "chart", "copy", filepath.Join(repoDir, "apps", "alpha", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	_, err = runOcto(repoDir, "chart", "push", filepath.Join(repoDir, "apps", "alpha", "v1.0.0", "r2"))
	require.NoError(t, err)

	// Land it on the base branch (forge contents API now reports it), then
	// try to modify it in a partitioned push.
	api.mu.Lock()
	api.merged = true
	api.mu.Unlock()
	testutil.RunGit(t, bareOrigin, "branch", "-f", "main", "refs/heads/octo/apps/alpha/v1.0.0/r2")
	testutil.RunGit(t, repoDir, "fetch", "origin")
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "apps", "alpha", "v1.0.0", "r2", "extra.txt"), []byte("hi\n"), 0o600))

	_, err = runOcto(repoDir, "chart", "push", repoDir)
	require.ErrorIs(t, err, publish.ErrAlreadyPublished)
}

// TestChartPushMonorepoScopedDir covers pushing a subdirectory: only pending
// changes under that dir are partitioned, not the whole repo.
func TestChartPushMonorepoScopedDir(t *testing.T) {
	api := &fakeForgeAPI{}
	runOcto, repoDir, _ := setupMonorepoForgeTest(t, api)

	// Pending changes in both alpha and beta.
	_, err := runOcto(repoDir, "chart", "copy", filepath.Join(repoDir, "apps", "alpha", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "apps", "beta", "v1.0.0", "r1", "extra.txt"), []byte("hi\n"), 0o600))

	out, err := runOcto(repoDir, "chart", "push", "--dry-run", filepath.Join(repoDir, "apps", "alpha"))
	require.NoError(t, err)
	require.Contains(t, out, "bucket app:alpha:")
	require.NotContains(t, out, "bucket app:beta:")
	require.NotContains(t, out, "bucket global:")
}

// TestChartPushRolePrechecks covers the signing-role pre-checks end to end:
// the local key must hold an active entry of the role each pending commit
// requires - signer for history commits, maintainer for store edits - derived
// from the pending paths. Role stripping is uncommitted: the pre-checks read
// the working-tree store, and a single-dir push stages only its version dir.
func TestChartPushRolePrechecks(t *testing.T) {
	stripRole := func(t *testing.T, repoDir string, role string) {
		t.Helper()
		require.NoError(t, os.RemoveAll(filepath.Join(repoDir, "signing", role)))
	}
	initChart := func(t *testing.T, runOcto func(cwd string, args ...string) (string, error), repoDir string) string {
		t.Helper()
		v1r1 := filepath.Join(repoDir, "apps", "myapp", "v1.0.0", "r1")
		_, err := runOcto(repoDir, "chart", "init", v1r1)
		require.NoError(t, err)
		return v1r1
	}
	// commitPushChart lands a chart on origin main so the only pending change
	// afterwards is the role strip; pushAll vets the module before the key
	// check, so the module needs a committed chart package.
	commitPushChart := func(t *testing.T, runOcto func(cwd string, args ...string) (string, error), repoDir string) {
		t.Helper()
		initChart(t, runOcto, repoDir)
		testutil.RunGit(t, repoDir, "add", "-A")
		testutil.RunGit(t, repoDir, "commit", "-S", "-m", "release myapp v1.0.0/r1")
		testutil.RunGit(t, repoDir, "push", "origin", "main")
	}

	t.Run("maintainer-only key cannot push a chart (history needs signer)", func(t *testing.T) {
		runOcto, repoDir, _ := setupPushForgeTest(t, &fakeForgeAPI{})
		stripRole(t, repoDir, "signer")
		v1r1 := initChart(t, runOcto, repoDir)
		_, err := runOcto(repoDir, "chart", "push", "--dry-run", v1r1)
		require.ErrorIs(t, err, octogit.ErrUnauthorizedCommit)
	})

	t.Run("signer-only key can push a chart", func(t *testing.T) {
		runOcto, repoDir, _ := setupPushForgeTest(t, &fakeForgeAPI{})
		stripRole(t, repoDir, "maintainer")
		v1r1 := initChart(t, runOcto, repoDir)
		out, err := runOcto(repoDir, "chart", "push", "--dry-run", v1r1)
		require.NoError(t, err)
		require.Contains(t, out, "dry-run ok")
	})

	t.Run("signer-only key cannot push a store edit (key change needs maintainer)", func(t *testing.T) {
		runOcto, repoDir, _ := setupPushForgeTest(t, &fakeForgeAPI{})
		commitPushChart(t, runOcto, repoDir)
		// The stripped maintainer/ dir is itself a pending signing/ change.
		stripRole(t, repoDir, "maintainer")
		_, err := runOcto(repoDir, "chart", "push", "--dry-run", repoDir)
		require.ErrorIs(t, err, octogit.ErrUnauthorizedStoreEdit)
	})

	t.Run("maintainer-only key can push a store-only change", func(t *testing.T) {
		runOcto, repoDir, _ := setupPushForgeTest(t, &fakeForgeAPI{})
		commitPushChart(t, runOcto, repoDir)
		// Pending change is only the stripped signer/ dir: one store-edit commit.
		stripRole(t, repoDir, "signer")
		out, err := runOcto(repoDir, "chart", "push", "--dry-run", repoDir)
		require.NoError(t, err)
		require.Contains(t, out, "dry-run ok")
	})

	t.Run("maintainer-only key cannot push mixed chart and key changes", func(t *testing.T) {
		runOcto, repoDir, _ := setupPushForgeTest(t, &fakeForgeAPI{})
		stripRole(t, repoDir, "signer")
		initChart(t, runOcto, repoDir)
		// Pending: apps/ (app bucket, history) + signing/ deletion (global, store edit).
		_, err := runOcto(repoDir, "chart", "push", "--dry-run", repoDir)
		require.ErrorIs(t, err, octogit.ErrUnauthorizedCommit)
	})

	t.Run("dual key pushes mixed changes", func(t *testing.T) {
		runOcto, repoDir, _ := setupPushForgeTest(t, &fakeForgeAPI{})
		initChart(t, runOcto, repoDir)
		out, err := runOcto(repoDir, "chart", "push", "--dry-run", repoDir)
		require.NoError(t, err)
		require.Contains(t, out, "dry-run ok")
	})
}
