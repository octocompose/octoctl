package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/publish"
	"github.com/octocompose/octoctl/internal/testutil"
)

type mergeTestFixture struct {
	bareOrigin       string
	maintRepo        string
	contribRepo      string
	maintPriv        string
	maintFingerprint string
}

func setupMergeFixture(t *testing.T) mergeTestFixture {
	t.Helper()

	testutil.GitIdentity(t)

	keysDir := t.TempDir()
	maintPriv, maintPub := testutil.GenSSHKeyPair(t, keysDir, "maint")
	maintFingerprint := testutil.PubKeyFingerprint(t, maintPub)

	base := t.TempDir()
	bareOrigin := filepath.Join(base, "origin.git")
	maintRepo := filepath.Join(base, "maint-charts")
	contribRepo := filepath.Join(base, "contrib-charts")

	require.NoError(t, os.MkdirAll(bareOrigin, 0o750))
	testutil.RunGit(t, bareOrigin, "init", "--bare", "-b", "main")

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(base, []string{"octo", "chart", "init", "--repo", maintRepo})
	eng.GlobalConfigPath = ""
	eng.Out = &out
	eng.Err = &errBuf
	require.NoError(t, run(context.Background(), eng))

	testutil.RunGit(t, maintRepo, "init", "-b", "main")
	testutil.RunGit(t, maintRepo, "config", "user.name", "Maintainer")
	testutil.RunGit(t, maintRepo, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, maintRepo, "config", "gpg.format", "ssh")
	testutil.RunGit(t, maintRepo, "config", "user.signingkey", maintPriv)
	testutil.RunGit(t, maintRepo, "remote", "add", "origin", bareOrigin)
	testutil.WriteSigningKey(t, maintRepo, "maintainer", maintPub)

	// Bootstrap existing released apps on main: flat apps/myapp/v1.0.0/r1 and
	// nested apps/vendor/demo/v1.0.0/r1.
	v1r1 := filepath.Join(maintRepo, "apps", "myapp", "v1.0.0", "r1")
	out.Reset()
	eng = octo.NewEngine(maintRepo, []string{"octo", "chart", "init", v1r1})
	eng.GlobalConfigPath = ""
	eng.Out = &out
	eng.Err = &errBuf
	require.NoError(t, run(context.Background(), eng))

	nestedV1R1 := filepath.Join(maintRepo, "apps", "vendor", "demo", "v1.0.0", "r1")
	out.Reset()
	eng = octo.NewEngine(maintRepo, []string{"octo", "chart", "init", nestedV1R1})
	eng.GlobalConfigPath = ""
	eng.Out = &out
	eng.Err = &errBuf
	require.NoError(t, run(context.Background(), eng))

	testutil.RunGit(t, maintRepo, "add", "cue.mod", "signing", "apps")
	testutil.RunGit(t, maintRepo, "commit", "-S", "-m", "chore: bootstrap charts repo")
	testutil.RunGit(t, maintRepo, "push", "-u", "origin", "main")

	// Set up contributor clone.
	testutil.RunGit(t, base, "clone", bareOrigin, contribRepo)
	testutil.RunGit(t, contribRepo, "config", "user.name", "External Contrib")
	testutil.RunGit(t, contribRepo, "config", "user.email", "contrib@example.com")
	testutil.RunGit(t, contribRepo, "config", "commit.gpgsign", "false")

	return mergeTestFixture{
		bareOrigin:       bareOrigin,
		maintRepo:        maintRepo,
		contribRepo:      contribRepo,
		maintPriv:        maintPriv,
		maintFingerprint: maintFingerprint,
	}
}

func pushPRBranch(t *testing.T, repoDir string, prID int, branch string) string {
	t.Helper()
	refspec := fmt.Sprintf("%s:refs/pull/%d/head", branch, prID)
	testutil.RunGit(t, repoDir, "push", "-f", "origin", refspec)
	return testutil.RunGit(t, repoDir, "rev-parse", branch)
}

func runMergeOcto(cwd string, globalCfg string, stdin string, args ...string) (string, error) {
	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(cwd, append([]string{"octo"}, args...))
	eng.GlobalConfigPath = globalCfg
	eng.Out = &out
	eng.Err = &errBuf
	if stdin != "" {
		eng.In = strings.NewReader(stdin)
	}
	err := run(context.Background(), eng)
	return out.String(), err
}

func TestParsePRArg(t *testing.T) {
	tests := []struct {
		name     string
		arg      string
		repoFlag string
		wantID   int
		wantRepo string
		wantErr  bool
	}{
		{name: "plain number", arg: "42", wantID: 42},
		{name: "hash number", arg: "#42", wantID: 42},
		{name: "number with repo flag", arg: "7", repoFlag: "github.com/octocompose/charts/", wantID: 7, wantRepo: "github.com/octocompose/charts"},
		{name: "github PR URL", arg: "https://github.com/octocompose/charts/pull/42", wantID: 42, wantRepo: "github.com/octocompose/charts"},
		{name: "github PR URL with files suffix", arg: "https://github.com/octocompose/charts/pull/42/files", wantID: 42, wantRepo: "github.com/octocompose/charts"},
		{name: "codeberg pulls URL", arg: "https://codeberg.org/team/charts/pulls/9", wantID: 9, wantRepo: "codeberg.org/team/charts"},
		{name: "matching repo flag and URL", arg: "https://github.com/octocompose/charts/pull/12", repoFlag: "github.com/octocompose/charts", wantID: 12, wantRepo: "github.com/octocompose/charts"},
		{name: "conflicting repo flag and URL", arg: "https://github.com/octocompose/charts/pull/12", repoFlag: "github.com/other/charts", wantErr: true},
		{name: "empty", arg: "", wantErr: true},
		{name: "zero", arg: "0", wantErr: true},
		{name: "negative", arg: "-5", wantErr: true},
		{name: "non-numeric", arg: "abc", wantErr: true},
		{name: "hash non-numeric", arg: "#abc", wantErr: true},
		{name: "malformed URL", arg: "https://github.com/octocompose/charts/issues/42", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id, repo, err := publish.ParsePRArg(tc.arg, tc.repoFlag)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantID, id)
			assert.Equal(t, tc.wantRepo, repo)
		})
	}
}

func TestOctoChartMergeSquashAndVerify(t *testing.T) {
	f := setupMergeFixture(t)

	// External contributor creates an unsigned PR branch adding apps/myapp/v1.0.0/r2.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-r2")
	_, err := runMergeOcto(f.contribRepo, "", "", "chart", "version", filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r2")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(myapp): add r2")
	pushPRBranch(t, f.contribRepo, 1, "pr-r2")

	// Dirty the maintainer's working tree with an untracked file: the --yes
	// auto-pull must fast-forward HEAD but leave untracked files alone.
	dirtyFile := filepath.Join(f.maintRepo, "UNTRACKED.txt")
	require.NoError(t, os.WriteFile(dirtyFile, []byte("keep me\n"), 0o600))
	beforeHead := testutil.RunGit(t, f.maintRepo, "rev-parse", "HEAD")

	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "1")
	require.NoError(t, err)
	assert.Contains(t, out, "PR #1")
	assert.Contains(t, out, "apps/myapp/v1.0.0/r2")
	assert.Contains(t, out, "merged PR #1 into origin/main")
	assert.Contains(t, out, "pulled origin/main into")

	// Origin main advanced by 1 signed commit passing signature verification, with Co-authored-by trailer.
	originHead := testutil.RunGit(t, f.bareOrigin, "rev-parse", "refs/heads/main")
	assert.NotEqual(t, beforeHead, originHead)

	// --yes auto-pulled: the local branch fast-forwarded to the merged origin
	// main, and the untracked dirty file survived.
	assert.Equal(t, originHead, testutil.RunGit(t, f.maintRepo, "rev-parse", "HEAD"))
	dirtyData, err := os.ReadFile(dirtyFile)
	require.NoError(t, err)
	assert.Equal(t, "keep me\n", string(dirtyData))

	parents := strings.Fields(testutil.RunGit(t, f.bareOrigin, "show", "-s", "--format=%P", originHead))
	require.Len(t, parents, 1)
	assert.Equal(t, beforeHead, parents[0])

	testutil.VerifySignedBy(t, f.bareOrigin, originHead, f.maintFingerprint)

	commitBody := testutil.RunGit(t, f.bareOrigin, "show", "-s", "--format=%B", originHead)
	assert.Contains(t, commitBody, "Co-authored-by: External Contrib <contrib@example.com>")
}

func TestOctoChartMergeStrategyMergeAndFF(t *testing.T) {
	f := setupMergeFixture(t)

	// 1. Unsigned PR merged with --strategy merge creates a signed 2-parent merge commit.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-merge")
	_, err := runMergeOcto(f.contribRepo, "", "", "chart", "version", filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r2")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(myapp): add r2")
	prHead := pushPRBranch(t, f.contribRepo, 2, "pr-merge")

	// --strategy ff MUST fail on unsigned commit.
	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "--strategy", "ff", "2")
	require.ErrorIs(t, err, octogit.ErrUnsignedCommit)

	// --strategy merge succeeds and produces a 2-parent signed merge commit.
	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "--strategy", "merge", "-m", "merge pr 2", "2")
	require.NoError(t, err)
	assert.Contains(t, out, "merged PR #2 into origin/main")

	originHead := testutil.RunGit(t, f.bareOrigin, "rev-parse", "refs/heads/main")
	parents := strings.Fields(testutil.RunGit(t, f.bareOrigin, "show", "-s", "--format=%P", originHead))
	require.Len(t, parents, 2)
	assert.Equal(t, prHead, parents[1])

	testutil.VerifySignedBy(t, f.bareOrigin, originHead, f.maintFingerprint)
	require.NoError(t, err)

	// 2. Signed PR branch on top of current origin/main succeeds with --strategy ff.
	testutil.RunGit(t, f.contribRepo, "fetch", "origin")
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-ff", "origin/main")
	testutil.RunGit(t, f.contribRepo, "config", "gpg.format", "ssh")
	testutil.RunGit(t, f.contribRepo, "config", "user.signingkey", f.maintPriv)
	_, err = runMergeOcto(f.contribRepo, "", "", "chart", "version", filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1"), "r3")
	require.NoError(t, err)
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r3")
	testutil.RunGit(t, f.contribRepo, "commit", "-S", "-m", "feat(myapp): add r3")
	ffHead := pushPRBranch(t, f.contribRepo, 3, "pr-ff")

	out, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "--strategy", "ff", "3")
	require.NoError(t, err)
	assert.Contains(t, out, "merged PR #3 into origin/main")
	assert.Equal(t, ffHead, testutil.RunGit(t, f.bareOrigin, "rev-parse", "refs/heads/main"))
}

func TestOctoChartMergeImmutabilityAndCUEGuards(t *testing.T) {
	f := setupMergeFixture(t)

	// 1. Modifying an existing file under apps/ fails with publish.ErrImmutabilityViolation.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-modify", "origin/main")
	chartPath := filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1", "chart.cue")
	orig, err := os.ReadFile(chartPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(chartPath, append(orig, []byte("\n// tampered\n")...), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r1/chart.cue")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "tamper r1")
	pushPRBranch(t, f.contribRepo, 10, "pr-modify")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "10")
	require.ErrorIs(t, err, publish.ErrImmutabilityViolation)

	// 2. Adding a file into an already-released r1/ directory fails with publish.ErrAlreadyPublished.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-add-existing", "origin/main")
	require.NoError(t, os.WriteFile(filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1", "extra.txt"), []byte("hi\n"), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r1/extra.txt")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "add file into r1")
	pushPRBranch(t, f.contribRepo, 11, "pr-add-existing")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "11")
	require.ErrorIs(t, err, publish.ErrAlreadyPublished)

	// 3. Invalid CUE in a new version fails validation.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-bad-cue", "origin/main")
	badDir := filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r2")
	require.NoError(t, os.MkdirAll(badDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(badDir, "chart.cue"), []byte("package myapp\n{{{ broken cue\n"), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r2")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "bad cue")
	pushPRBranch(t, f.contribRepo, 12, "pr-bad-cue")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "12")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "validating CUE")

	// 4. Failing examples/full/compose.yaml in a new version fails validation.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-bad-example", "origin/main")
	_, err = runMergeOcto(f.contribRepo, "", "", "chart", "version", filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	badEx := filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r2", "examples", "full", "compose.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(badEx), 0o750))
	require.NoError(t, os.WriteFile(badEx, []byte("name: bad\nx-octocompose:\n  charts:\n    - chart: github.com/octocompose/charts/apps/myapp@v1.0.0/r2\n      values:\n        port: 999999\n"), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r2")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "bad example")
	pushPRBranch(t, f.contribRepo, 13, "pr-bad-example")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "13")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "example examples/full/compose.yaml failed validation")

	// 5. Failing examples/default/values.yaml (bad values key) fails validation too.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-bad-values", "origin/main")
	_, err = runMergeOcto(f.contribRepo, "", "", "chart", "version", filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	badValues := filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r2", "examples", "default", "values.yaml")
	require.NoError(t, os.WriteFile(badValues, []byte("port: 999999\n"), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r2")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "bad values example")
	pushPRBranch(t, f.contribRepo, 14, "pr-bad-values")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "14")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "example examples/default/values.yaml failed validation")

	// 6. A new nested release apps/vendor/demo/v1.0.0/r2 is accepted as new.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-nested-new", "origin/main")
	_, err = runMergeOcto(f.contribRepo, "", "", "chart", "version", filepath.Join(f.contribRepo, "apps", "vendor", "demo", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	testutil.RunGit(t, f.contribRepo, "add", "apps/vendor/demo/v1.0.0/r2")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(demo): add nested r2")
	pushPRBranch(t, f.contribRepo, 16, "pr-nested-new")

	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "16")
	require.NoError(t, err)
	assert.Contains(t, out, "apps/vendor/demo/v1.0.0/r2")

	// 7. Adding a file into the already-released nested r1/ fails with publish.ErrAlreadyPublished.
	testutil.RunGit(t, f.contribRepo, "fetch", "origin")
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-nested-existing", "origin/main")
	require.NoError(t, os.WriteFile(filepath.Join(f.contribRepo, "apps", "vendor", "demo", "v1.0.0", "r1", "extra.txt"), []byte("hi\n"), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "apps/vendor/demo/v1.0.0/r1/extra.txt")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "add file into nested r1")
	pushPRBranch(t, f.contribRepo, 17, "pr-nested-existing")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "17")
	require.ErrorIs(t, err, publish.ErrAlreadyPublished)

	// 8. A compose.yaml example with a bare (unpinned) ref is rejected.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-bare-ref", "origin/main")
	_, err = runMergeOcto(f.contribRepo, "", "", "chart", "version", filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	bareEx := filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r2", "examples", "full", "compose.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(bareEx), 0o750))
	require.NoError(t, os.WriteFile(bareEx, []byte("name: bare\nx-octocompose:\n  charts:\n    - chart: github.com/octocompose/charts/apps/myapp\n      values:\n        port: 8080\n"), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r2")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "bare ref example")
	pushPRBranch(t, f.contribRepo, 15, "pr-bare-ref")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "15")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bare ref without @<semver>/r<N>")
}

func TestOctoChartMergePackageValidation(t *testing.T) {
	f := setupMergeFixture(t)

	// 1. A new library package (package.cue plus a version dir) merges cleanly.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-lib-ok", "origin/main")
	redisPkg := filepath.Join(f.contribRepo, "packages", "library", "redis")
	require.NoError(t, os.MkdirAll(filepath.Join(redisPkg, "v7.4.0", "r1"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(redisPkg, "package.cue"), []byte(`package pkg

import v7 "github.com/octocompose/charts/packages/library/redis/v7.4.0/r1:ver"

tags: {
	"v7":     v7.#Service
	"latest": v7.#Service
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(redisPkg, "v7.4.0", "r1", "version.cue"), []byte(`package ver

#Service: {
	image:   *"docker.io/library/redis:7.4.0" | string
	restart: *"always" | string
	...
}
`), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "packages/library/redis")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(library): add redis package")
	pushPRBranch(t, f.contribRepo, 20, "pr-lib-ok")

	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "20")
	require.NoError(t, err)
	assert.Contains(t, out, "packages/library/redis/package.cue")

	pkgBlob := testutil.RunGit(t, f.bareOrigin, "show", "refs/heads/main:packages/library/redis/package.cue")
	assert.Contains(t, pkgBlob, "v7.#Service")

	// 2. An app consuming the package tag merges and cross-validates.
	testutil.RunGit(t, f.contribRepo, "fetch", "origin")
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-app-using-lib", "origin/main")
	appDir := filepath.Join(f.contribRepo, "apps", "cacheapp", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(appDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(appDir, "chart.cue"), []byte("package cacheapp\n\nmeta: name: \"cacheapp\"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(appDir, "services.cue"), []byte(`package cacheapp

import redis "github.com/octocompose/charts/packages/library/redis:pkg"

services: cache: redis.tags."v7" & {
	restart: "always"
}
`), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "apps/cacheapp/v1.0.0/r1")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(apps): add cacheapp using the redis package")
	pushPRBranch(t, f.contribRepo, 21, "pr-app-using-lib")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "21")
	require.NoError(t, err)

	// 3. Invalid CUE inside a new version dir is rejected.
	newVersion := func(t *testing.T, verDir string, body string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(verDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(verDir, "version.cue"), []byte(body), 0o600))
	}
	testutil.RunGit(t, f.contribRepo, "fetch", "origin")
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-lib-bad-cue", "origin/main")
	newVersion(t, filepath.Join(redisPkg, "v7.4.1", "r1"), "package ver\n\n#Service: {\n\timage: \n")
	testutil.RunGit(t, f.contribRepo, "add", "packages/library/redis/v7.4.1")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "fix(library): broken cue")
	pushPRBranch(t, f.contribRepo, 22, "pr-lib-bad-cue")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "22")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "validating package version packages/library/redis/v7.4.1/r1")

	// 4. An edit inside an existing version dir is an immutability violation.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-lib-edit-r1", "origin/main")
	require.NoError(t, os.WriteFile(filepath.Join(redisPkg, "v7.4.0", "r1", "version.cue"), []byte(`package ver

#Service: {
	image:   *"docker.io/library/redis:7.4.0" | string
	restart: *"never" | string
	...
}
`), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "packages/library/redis/v7.4.0/r1/version.cue")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "fix(library): edit released version dir")
	pushPRBranch(t, f.contribRepo, 23, "pr-lib-edit-r1")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "23")
	require.Error(t, err)
	require.ErrorIs(t, err, publish.ErrImmutabilityViolation)

	// 5. Re-adding a file to a published version dir is ErrAlreadyPublished.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-lib-readd", "origin/main")
	require.NoError(t, os.WriteFile(filepath.Join(redisPkg, "v7.4.0", "r1", "extra.cue"), []byte("package ver\n\nx: 1\n"), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "packages/library/redis/v7.4.0/r1/extra.cue")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "fix(library): add file to released version dir")
	pushPRBranch(t, f.contribRepo, 24, "pr-lib-readd")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "24")
	require.Error(t, err)
	require.ErrorIs(t, err, publish.ErrAlreadyPublished)

	// 6. A package.cue re-binding to a new version dir succeeds and re-validates apps.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-lib-rebind", "origin/main")
	newVersion(t, filepath.Join(redisPkg, "v7.4.1", "r1"), `package ver

#Service: {
	image:   *"docker.io/library/redis:7.4.1" | string
	restart: *"always" | string
	...
}
`)
	require.NoError(t, os.WriteFile(filepath.Join(redisPkg, "package.cue"), []byte(`package pkg

import (
	v7  "github.com/octocompose/charts/packages/library/redis/v7.4.0/r1:ver"
	v74 "github.com/octocompose/charts/packages/library/redis/v7.4.1/r1:ver"
)

tags: {
	"v7":     v7.#Service
	"latest": v74.#Service
}
`), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "packages/library/redis")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(library): move latest to 7.4.1")
	pushPRBranch(t, f.contribRepo, 25, "pr-lib-rebind")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "25")
	require.NoError(t, err)

	// 7. A re-binding that breaks an existing app is rejected.
	testutil.RunGit(t, f.contribRepo, "fetch", "origin")
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-lib-breaks-app", "origin/main")
	newVersion(t, filepath.Join(redisPkg, "v7.4.2", "r1"), `package ver

#Service: {
	image:   *"docker.io/library/redis:7.4.2" | string
	restart: "no"
}
`)
	require.NoError(t, os.WriteFile(filepath.Join(redisPkg, "package.cue"), []byte(`package pkg

import v742 "github.com/octocompose/charts/packages/library/redis/v7.4.2/r1:ver"

tags: {
	"v7":     v742.#Service
	"latest": v742.#Service
}
`), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "packages/library/redis")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(library): tighten restart")
	pushPRBranch(t, f.contribRepo, 26, "pr-lib-breaks-app")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "26")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "validating apps/ after package update")

	// 8. A version file declaring pkg is rejected even when no tag imports it.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-lib-drifted-clause", "origin/main")
	newVersion(t, filepath.Join(redisPkg, "v7.4.3", "r1"), `package pkg

#Service: {
	image: *"docker.io/library/redis:7.4.3" | string
}
`)
	testutil.RunGit(t, f.contribRepo, "add", "packages/library/redis/v7.4.3")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(library): add drifted version dir")
	pushPRBranch(t, f.contribRepo, 27, "pr-lib-drifted-clause")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "27")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `declares package "pkg", expected "ver"`)

	// 9. A version-named dir without r<N> children is rejected.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-lib-no-rev", "origin/main")
	require.NoError(t, os.MkdirAll(filepath.Join(redisPkg, "v7.4.4"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(redisPkg, "v7.4.4", "redis.cue"), []byte("package ver\n\n#Service: {}\n"), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "packages/library/redis/v7.4.4")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(library): version dir without revision")
	pushPRBranch(t, f.contribRepo, 28, "pr-lib-no-rev")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "28")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "version dir v7.4.4 has no r<N> revision")

	// 10. Any kind under packages/ carries the same rules: a package merges,
	// and its released version dir is immutable.
	testutil.RunGit(t, f.contribRepo, "fetch", "origin")
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-media-pkg", "origin/main")
	mediaPkg := filepath.Join(f.contribRepo, "packages", "media", "jellyfin")
	newVersion(t, filepath.Join(mediaPkg, "v10.9.0", "r1"), `package ver

#Service: {
	image:   *"docker.io/jellyfin/jellyfin:10.9.0" | string
	restart: *"always" | string
	...
}
`)
	require.NoError(t, os.WriteFile(filepath.Join(mediaPkg, "package.cue"), []byte(`package pkg

import v109 "github.com/octocompose/charts/packages/media/jellyfin/v10.9.0/r1:ver"

tags: "latest": v109.#Service
`), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "packages/media/jellyfin")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(media): add jellyfin package")
	pushPRBranch(t, f.contribRepo, 29, "pr-media-pkg")

	out, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "29")
	require.NoError(t, err)
	assert.Contains(t, out, "packages/media/jellyfin/package.cue")

	testutil.RunGit(t, f.contribRepo, "fetch", "origin")
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-media-edit-r1", "origin/main")
	require.NoError(t, os.WriteFile(filepath.Join(mediaPkg, "v10.9.0", "r1", "version.cue"), []byte(`package ver

#Service: {
	image:   *"docker.io/jellyfin/jellyfin:10.9.1" | string
	restart: *"always" | string
	...
}
`), 0o600))
	testutil.RunGit(t, f.contribRepo, "add", "packages/media/jellyfin/v10.9.0/r1/version.cue")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "fix(media): edit released version dir")
	pushPRBranch(t, f.contribRepo, 30, "pr-media-edit-r1")

	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "30")
	require.Error(t, err)
	require.ErrorIs(t, err, publish.ErrImmutabilityViolation)
}

func TestOctoChartMergeWithRepoFlag(t *testing.T) {
	f := setupMergeFixture(t)

	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-remote", "origin/main")
	_, err := runMergeOcto(f.contribRepo, "", "", "chart", "version", filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r2")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(myapp): add r2 via remote")
	pushPRBranch(t, f.contribRepo, 5, "pr-remote")

	// Configure global git signing config via GIT_CONFIG_GLOBAL so temp clone can sign.
	gitCfgPath := filepath.Join(t.TempDir(), "gitconfig")
	gitCfg := fmt.Sprintf("[user]\n\tname = Maintainer\n\temail = maint@example.com\n\tsigningkey = %s\n[gpg]\n\tformat = ssh\n", f.maintPriv)
	require.NoError(t, os.WriteFile(gitCfgPath, []byte(gitCfg), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", gitCfgPath)

	// Global octoctl config rewrites example.com/team/charts to the local bare repo.
	globalCfgPath := filepath.Join(t.TempDir(), "config.yaml")
	globalCfg := fmt.Sprintf("octoctl:\n  repos:\n    rewrite:\n      example.com/team/charts: %s\n", filepath.ToSlash(f.bareOrigin))
	require.NoError(t, os.WriteFile(globalCfgPath, []byte(globalCfg), 0o600))

	unrelatedDir := t.TempDir()
	out, err := runMergeOcto(unrelatedDir, globalCfgPath, "", "chart", "merge", "--yes", "--repo", "example.com/team/charts", "5")
	require.NoError(t, err)
	assert.Contains(t, out, "merged PR #5 into example.com/team/charts/main")

	originHead := testutil.RunGit(t, f.bareOrigin, "rev-parse", "refs/heads/main")
	testutil.VerifySignedBy(t, f.bareOrigin, originHead, f.maintFingerprint)
	require.NoError(t, err)
}

func TestOctoChartMergeDryRunAndSignersWarning(t *testing.T) {
	f := setupMergeFixture(t)

	keysDir := t.TempDir()
	_, newMaintPub := testutil.GenSSHKeyPair(t, keysDir, "alice")
	aliceFingerprint := testutil.PubKeyFingerprint(t, newMaintPub)

	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-signer", "origin/main")
	testutil.WriteSigningKey(t, f.contribRepo, "maintainer", newMaintPub)
	testutil.RunGit(t, f.contribRepo, "add", "signing")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "chore(signing): add alice")
	pushPRBranch(t, f.contribRepo, 6, "pr-signer")

	beforeOrigin := testutil.RunGit(t, f.bareOrigin, "rev-parse", "refs/heads/main")

	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--dry-run", "6")
	require.NoError(t, err)
	assert.Contains(t, out, "WARNING: this PR modifies signing/:")
	assert.Contains(t, out, "signing/maintainer/")
	assert.Contains(t, out, aliceFingerprint)
	assert.Contains(t, out, "dry-run ok")
	assert.Equal(t, beforeOrigin, testutil.RunGit(t, f.bareOrigin, "rev-parse", "refs/heads/main"))

	// Interactive prompt abort when answering "n" also leaves origin untouched.
	_, err = runMergeOcto(f.maintRepo, "", "n\n", "chart", "merge", "6")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "aborted by user")
	assert.Equal(t, beforeOrigin, testutil.RunGit(t, f.bareOrigin, "rev-parse", "refs/heads/main"))
}

func TestOctoChartMergeGitHubMetadata(t *testing.T) {
	f := setupMergeFixture(t)

	// Point the maint repo's origin at a github.com URL (rewritten to the bare
	// path for transport) so merge resolves the forge and fetches PR metadata
	// from the fake API.
	testutil.RunGit(t, f.maintRepo, "remote", "set-url", "origin", "https://github.com/octocompose/charts.git")
	testutil.RunGit(t, f.maintRepo, "config", "url."+f.bareOrigin+".insteadOf", "https://github.com/octocompose/charts.git")

	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-gh", "origin/main")
	_, err := runMergeOcto(f.contribRepo, "", "", "chart", "version", filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r2")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(myapp): add r2")
	prHead := pushPRBranch(t, f.contribRepo, 42, "pr-gh")

	var prPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/repos/octocompose/charts/pulls/42" {
			_ = json.NewEncoder(w).Encode(prPayload)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	// No real gh auth in tests; the backend is unauthenticated (public reads).
	t.Setenv("GH_CONFIG_DIR", t.TempDir())
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("OCTOCOMPOSE_GITHUB_API", srv.URL)

	// 1. Draft PR is rejected.
	prPayload = map[string]any{
		"number": 42, "title": "Draft PR", "state": "open", "draft": true, "merged": false,
		"base": map[string]string{"ref": "main"},
		"head": map[string]string{"sha": prHead},
	}
	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "42")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "draft")

	// 2. Closed PR is rejected.
	prPayload = map[string]any{
		"number": 42, "title": "Closed PR", "state": "closed", "draft": false, "merged": false,
		"base": map[string]string{"ref": "main"},
		"head": map[string]string{"sha": prHead},
	}
	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "42")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "closed")

	// 3. HeadSHA mismatch is rejected.
	prPayload = map[string]any{
		"number": 42, "title": "Force pushed PR", "state": "open", "draft": false, "merged": false,
		"base": map[string]string{"ref": "main"},
		"head": map[string]string{"sha": "0000000000000000000000000000000000000000"},
	}
	_, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "42")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "head SHA mismatch")

	// 4. Open PR with matching HeadSHA merges with PR title and Co-authored-by trailer.
	prPayload = map[string]any{
		"number": 42, "title": "feat(myapp): release r2", "state": "open", "draft": false, "merged": false,
		"base": map[string]string{"ref": "main"},
		"head": map[string]string{"sha": prHead},
		"user": map[string]any{"login": "octocat", "id": 12345},
	}
	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "42")
	require.NoError(t, err)
	assert.Contains(t, out, "PR #42: feat(myapp): release r2")
	assert.Contains(t, out, "merged PR #42 into origin/main")

	originHead := testutil.RunGit(t, f.bareOrigin, "rev-parse", "refs/heads/main")
	commitBody := testutil.RunGit(t, f.bareOrigin, "show", "-s", "--format=%B", originHead)
	assert.Contains(t, commitBody, "feat(myapp): release r2 (#42)")
	// The forge's normalized user carries no numeric ID, so the Co-authored-by
	// trailer comes from the PR head commit's author.
	assert.Contains(t, commitBody, "Co-authored-by: External Contrib <contrib@example.com>")
}

func TestOctoChartMergeStaleBranchAppliesPatchOnTopOfBase(t *testing.T) {
	f := setupMergeFixture(t)

	// Two PR branches cut from the same origin/main, each adding a different
	// release: PR 30 adds r2, PR 31 adds r3. This mirrors pushing two charts
	// back-to-back before the first one is merged.
	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-r2", "origin/main")
	_, err := runMergeOcto(f.contribRepo, "", "", "chart", "version", filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1"), "r2")
	require.NoError(t, err)
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r2")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(myapp): add r2")
	pushPRBranch(t, f.contribRepo, 30, "pr-r2")

	testutil.RunGit(t, f.contribRepo, "checkout", "-b", "pr-r3", "origin/main")
	_, err = runMergeOcto(f.contribRepo, "", "", "chart", "version", filepath.Join(f.contribRepo, "apps", "myapp", "v1.0.0", "r1"), "r3")
	require.NoError(t, err)
	testutil.RunGit(t, f.contribRepo, "add", "apps/myapp/v1.0.0/r3")
	testutil.RunGit(t, f.contribRepo, "commit", "-m", "feat(myapp): add r3")
	pushPRBranch(t, f.contribRepo, 31, "pr-r3")

	// Merge PR 30 first: origin/main gains r2.
	out, err := runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "30")
	require.NoError(t, err)
	assert.Contains(t, out, "merged PR #30 into origin/main")

	// Merge PR 31, whose branch predates r2. Its r3 patch applies on top of
	// the current main; staging the PR tree wholesale used to fail here with
	// an immutability violation on the r2 files.
	out, err = runMergeOcto(f.maintRepo, "", "", "chart", "merge", "--yes", "31")
	require.NoError(t, err)
	assert.Contains(t, out, "apps/myapp/v1.0.0/r3")
	assert.Contains(t, out, "merged PR #31 into origin/main")

	// Origin main holds both releases, and the PR 31 merge commit adds only
	// r3 on top of the previous main, signed by the maintainer.
	originHead := testutil.RunGit(t, f.bareOrigin, "rev-parse", "refs/heads/main")
	testutil.VerifySignedBy(t, f.bareOrigin, originHead, f.maintFingerprint)

	for _, p := range []string{
		"apps/myapp/v1.0.0/r1/chart.cue",
		"apps/myapp/v1.0.0/r2/chart.cue",
		"apps/myapp/v1.0.0/r3/chart.cue",
	} {
		ok, err := octogit.PathExists(context.Background(), f.bareOrigin, originHead, p)
		require.NoError(t, err)
		assert.True(t, ok, "origin/main missing %s", p)
	}

	diff := testutil.RunGit(t, f.bareOrigin, "diff", "--name-status", "refs/heads/main~1", "refs/heads/main")
	assert.NotContains(t, diff, "v1.0.0/r2")
	assert.Contains(t, diff, "apps/myapp/v1.0.0/r3/chart.cue")
}
