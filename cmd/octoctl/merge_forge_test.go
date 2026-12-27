package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/testutil"
)

// mergeForgeAPI is a fake GitHub API for chart merge close-out tests: PR
// reads (with merged derived from the bare repo like a real forge), PR
// close, and issue comments.
type mergeForgeAPI struct {
	mu         sync.Mutex
	bareOrigin string
	prs        map[string]map[string]any
	comments   []string
	closed     map[string]bool
	patchCalls int
	failWrites bool
}

func (f *mergeForgeAPI) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()

		const prPrefix = "/api/v3/repos/acme/charts/pulls/"
		const issuePrefix = "/api/v3/repos/acme/charts/issues/"
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, prPrefix):
			num := strings.TrimPrefix(r.URL.Path, prPrefix)
			pr, ok := f.prs[num]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
				return
			}
			// A real forge derives merged from git: head ancestor of base.
			head, _ := pr["head"].(map[string]any)
			headSHA, _ := head["sha"].(string)
			if f.bareOrigin != "" && headSHA != "" {
				cmd := exec.CommandContext(context.Background(), "git", "-C", f.bareOrigin, "merge-base", "--is-ancestor", headSHA, "refs/heads/main") //nolint:gosec // test fixture paths
				if cmd.Run() == nil {
					pr["merged"] = true
					pr["state"] = "closed"
				}
			}
			_ = json.NewEncoder(w).Encode(pr)
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, prPrefix):
			if f.failWrites {
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "boom"})
				return
			}
			num := strings.TrimPrefix(r.URL.Path, prPrefix)
			n, _ := strconv.Atoi(num)
			f.patchCalls++
			f.closed[num] = true
			_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "state": "closed"})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, issuePrefix) && strings.HasSuffix(r.URL.Path, "/comments"):
			if f.failWrites {
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "boom"})
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			text, _ := body["body"].(string)
			f.comments = append(f.comments, text)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": len(f.comments), "body": text})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func (f *mergeForgeAPI) closedPR(num string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed[num]
}

func (f *mergeForgeAPI) commentBodies() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.comments...)
}

func (f *mergeForgeAPI) patches() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.patchCalls
}

// setupMergeForge rewires the fixture's maintRepo origin at a fake forge host
// (transport still goes to the bare repo via insteadOf) and points the forge
// API environment at a fake server.
func setupMergeForge(t *testing.T, f mergeTestFixture, api *mergeForgeAPI) {
	t.Helper()
	srv := httptest.NewServer(api.handler())
	t.Cleanup(srv.Close)
	api.bareOrigin = f.bareOrigin
	api.prs = map[string]map[string]any{}
	api.closed = map[string]bool{}

	testutil.RunGit(t, f.maintRepo, "remote", "set-url", "origin", "https://forge.test/acme/charts.git")
	testutil.RunGit(t, f.maintRepo, "config", "url."+f.bareOrigin+".insteadOf", "https://forge.test/acme/charts.git")
	t.Setenv("GH_CONFIG_DIR", t.TempDir())
	t.Setenv("GITHUB_TOKEN", "test-token")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("OCTOCOMPOSE_FORGE_TOKEN", "")
	t.Setenv("OCTOCOMPOSE_FORGE_TYPE", "github")
	t.Setenv("OCTOCOMPOSE_FORGE_API", srv.URL)
}

// seedForgePR registers an open PR payload on the fake forge with the given
// head SHA, so the merge head-SHA check passes.
func seedForgePR(t *testing.T, api *mergeForgeAPI, num int, headSHA string) {
	t.Helper()
	api.mu.Lock()
	defer api.mu.Unlock()
	api.prs[strconv.Itoa(num)] = map[string]any{
		"number":   num,
		"title":    "feat: PR",
		"state":    "open",
		"draft":    false,
		"merged":   false,
		"html_url": fmt.Sprintf("https://forge.test/acme/charts/pull/%d", num),
		"head":     map[string]any{"ref": "pr", "sha": headSHA},
		"base":     map[string]any{"ref": "main"},
		"user":     map[string]any{"login": "contrib"},
	}
}

// pushAppPR creates the standard contributor PR adding apps/myapp/v1.0.0/r2
// and returns its head SHA.
func pushAppPR(t *testing.T, f mergeTestFixture, prID int, branch string) string {
	t.Helper()
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", branch)
	_, err := runMergeOcto(f.contribRepo, "", "", "chart", "version", filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r2")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(myapp): add r2")
	return pushPRBranch(t, f.contribRepo, prID, branch)
}

func TestOctoChartMergeClosesSquashPR(t *testing.T) {
	f := setupMergeFixture(t)
	api := &mergeForgeAPI{}
	setupMergeForge(t, f, api)

	prHead := pushAppPR(t, f, 1, "pr-r2")
	seedForgePR(t, api, 1, prHead)

	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "1")
	require.NoError(t, err)
	assert.Contains(t, out, "merged PR #1 into origin/main")
	assert.Contains(t, out, "closed PR #1 on forge.test")

	require.True(t, api.closedPR("1"), "squash merge closes the PR")
	bodies := api.commentBodies()
	require.Len(t, bodies, 1)
	originHead := testutil.RunGit(t, f.bareOrigin, "rev-parse", "refs/heads/main")
	assert.Contains(t, bodies[0], originHead[:12], "comment names the merge commit")
	assert.Contains(t, bodies[0], "squash")
}

func TestOctoChartMergeCloseFailureWarns(t *testing.T) {
	f := setupMergeFixture(t)
	api := &mergeForgeAPI{failWrites: true}
	setupMergeForge(t, f, api)

	prHead := pushAppPR(t, f, 1, "pr-r2")
	seedForgePR(t, api, 1, prHead)

	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "1")
	require.NoError(t, err, "a failed close must not fail the merged command")
	assert.Contains(t, out, "merged PR #1 into origin/main")
	assert.Contains(t, out, "warning:")
	assert.False(t, api.closedPR("1"))
}

func TestOctoChartMergeNoTokenLeavesPROpen(t *testing.T) {
	f := setupMergeFixture(t)
	api := &mergeForgeAPI{}
	setupMergeForge(t, f, api)
	t.Setenv("GITHUB_TOKEN", "")

	prHead := pushAppPR(t, f, 1, "pr-r2")
	seedForgePR(t, api, 1, prHead)

	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "1")
	require.NoError(t, err)
	assert.Contains(t, out, "merged PR #1 into origin/main")
	assert.Contains(t, out, "no forge token")
	assert.Equal(t, 0, api.patches())
	assert.Empty(t, api.commentBodies())
}

func TestOctoChartMergeNoForgeStaysSilent(t *testing.T) {
	f := setupMergeFixture(t)

	pushAppPR(t, f, 1, "pr-r2")

	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "1")
	require.NoError(t, err)
	assert.Contains(t, out, "merged PR #1 into origin/main")
	assert.NotContains(t, out, "warning:", "no forge means nothing to close, not a warning")
	assert.NotContains(t, out, "closed PR")
}

func TestOctoChartMergeFFReportsMerged(t *testing.T) {
	f := setupMergeFixture(t)
	api := &mergeForgeAPI{}
	setupMergeForge(t, f, api)

	// ff requires a signed PR branch on top of origin/main.
	testutil.RunGit(t, f.contribRepo, "fetch", "origin")
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-ff", "origin/main")
	testutil.RunGit(t, f.contribRepo, "config", "gpg.format", "ssh")
	testutil.RunGit(t, f.contribRepo, "config", "user.signingkey", f.maintPriv)
	_, err := runMergeOcto(f.contribRepo, "", "", "chart", "version", filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r2")
	testutil.RunGit(t, f.contribRepo, "commit", "-S", "-m", "feat(myapp): add r2")
	prHead := pushPRBranch(t, f.contribRepo, 2, "pr-ff")
	seedForgePR(t, api, 2, prHead)

	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "--strategy", "ff", "2")
	require.NoError(t, err)
	assert.Contains(t, out, "merged PR #2 into origin/main")
	assert.Contains(t, out, "PR #2 marked as merged on forge.test")
	assert.Equal(t, 0, api.patches(), "ff merges must not close the PR behind the forge's back")
}

func TestOctoChartMergePullPromptDeclined(t *testing.T) {
	f := setupMergeFixture(t)
	pushAppPR(t, f, 1, "pr-r2")
	beforeHead := testutil.RunGit(t, f.maintRepo, "rev-parse", "HEAD")

	// y confirms the merge, n declines the pull.
	out, err := runMergeOcto(f.maintRepo, "", "y\nn\n", "chart", "merge", "1")
	require.NoError(t, err)
	assert.Contains(t, out, "merged PR #1 into origin/main")
	assert.Contains(t, out, "Pull origin/main into")
	assert.Equal(t, beforeHead, testutil.RunGit(t, f.maintRepo, "rev-parse", "HEAD"), "declined pull leaves the checkout behind")
}

func TestOctoChartMergePullPromptAccepted(t *testing.T) {
	f := setupMergeFixture(t)
	pushAppPR(t, f, 1, "pr-r2")

	out, err := runMergeOcto(f.maintRepo, "", "y\ny\n", "chart", "merge", "1")
	require.NoError(t, err)
	assert.Contains(t, out, "pulled origin/main into")
	originHead := testutil.RunGit(t, f.bareOrigin, "rev-parse", "refs/heads/main")
	assert.Equal(t, originHead, testutil.RunGit(t, f.maintRepo, "rev-parse", "HEAD"))
}

func TestOctoChartMergePullSkippedOnOtherBranch(t *testing.T) {
	f := setupMergeFixture(t)
	pushAppPR(t, f, 1, "pr-r2")

	testutil.RunGit(t, f.maintRepo, "checkout", "-b", "feature")
	featureHead := testutil.RunGit(t, f.maintRepo, "rev-parse", "HEAD")

	// --base main: without origin/HEAD in this init-ed fixture, the default
	// base would follow the local current branch.
	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "--base", "main", "1")
	require.NoError(t, err)
	assert.Contains(t, out, "merged PR #1 into origin/main")
	assert.Contains(t, out, "run git pull origin main in", "other branches get a hint, not a pull")
	assert.Equal(t, featureHead, testutil.RunGit(t, f.maintRepo, "rev-parse", "HEAD"))
}

func TestOctoChartMergePullFailureWarns(t *testing.T) {
	f := setupMergeFixture(t)
	pushAppPR(t, f, 1, "pr-r2")

	// Diverge the maintainer's main with a local commit.
	testutil.RunGit(t, f.maintRepo, "config", "commit.gpgsign", "false")
	require.NoError(t, os.WriteFile(filepath.Join(f.maintRepo, "local.txt"), []byte("local\n"), 0o600))
	testutil.RunGit(t, f.maintRepo, "add", "local.txt")
	testutil.RunGit(t, f.maintRepo, "commit", "-m", "local work")
	localHead := testutil.RunGit(t, f.maintRepo, "rev-parse", "HEAD")

	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "1")
	require.NoError(t, err, "a failed pull must not fail the merged command")
	assert.Contains(t, out, "merged PR #1 into origin/main")
	assert.Contains(t, out, "warning:")
	assert.Contains(t, out, "integrate manually")
	assert.Equal(t, localHead, testutil.RunGit(t, f.maintRepo, "rev-parse", "HEAD"))
}
