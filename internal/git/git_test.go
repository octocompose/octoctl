package git_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/git"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v failed: %s", args, string(out))
	return string(out)
}

func TestParseRef(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		wantRepo string
		wantURL  string
		wantSub  string
		wantVer  string
		wantErr  bool
	}{
		{
			name:     "github monorepo app with exact version and revision",
			raw:      "github.com/octocompose/charts/apps/penpot@v2.5.4/r1",
			wantRepo: "github.com/octocompose/charts",
			wantURL:  "https://github.com/octocompose/charts.git",
			wantSub:  "apps/penpot",
			wantVer:  "v2.5.4/r1",
		},
		{
			name:     "github monorepo app with semver only (latest revision)",
			raw:      "github.com/octocompose/charts/apps/penpot@v2.5.4-beta.1",
			wantRepo: "github.com/octocompose/charts",
			wantURL:  "https://github.com/octocompose/charts.git",
			wantSub:  "apps/penpot",
			wantVer:  "v2.5.4-beta.1",
		},
		{
			name:     "github monorepo app unversioned (used in compose.yaml)",
			raw:      "github.com/octocompose/charts/apps/penpot",
			wantRepo: "github.com/octocompose/charts",
			wantURL:  "https://github.com/octocompose/charts.git",
			wantSub:  "apps/penpot",
			wantVer:  "",
		},
		{
			name:     "custom git server with .git delimiter and subpath",
			raw:      "git.example.com/org/team/charts.git/apps/penpot@v2.19.5/r2",
			wantRepo: "git.example.com/org/team/charts",
			wantURL:  "https://git.example.com/org/team/charts.git",
			wantSub:  "apps/penpot",
			wantVer:  "v2.19.5/r2",
		},
		{
			name:     "standalone single-chart repo",
			raw:      "codeberg.org/alice/my-chart@v1.0.0/r1",
			wantRepo: "codeberg.org/alice/my-chart",
			wantURL:  "https://codeberg.org/alice/my-chart.git",
			wantSub:  "",
			wantVer:  "v1.0.0/r1",
		},
		{name: "empty ref", raw: "", wantErr: true},
		{name: "local relative path rejected", raw: "./apps/penpot", wantErr: true},
		{name: "https scheme rejected", raw: "https://github.com/octocompose/charts", wantErr: true},
		{name: "path traversal rejected", raw: "github.com/octocompose/../evil", wantErr: true},
		{name: "empty version after @", raw: "github.com/octocompose/charts/apps/penpot@", wantErr: true},
		{name: "invalid version uppercase", raw: "github.com/octocompose/charts/apps/penpot@v2.5.4-BETA.1/r1", wantErr: true},
		{name: "invalid revision r0", raw: "github.com/octocompose/charts/apps/penpot@v2.5.4/r0", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ref, err := git.ParseRef(tc.raw)
			if tc.wantErr {
				require.ErrorIs(t, err, git.ErrInvalidRef)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantRepo, ref.Repo)
			require.Equal(t, tc.wantURL, ref.CloneURL)
			require.Equal(t, tc.wantSub, ref.Subpath)
			require.Equal(t, tc.wantVer, ref.Version.String())
		})
	}
}

func TestResolveCloneURL(t *testing.T) {
	rules := map[string]string{
		"github.com/octocompose/charts": "git.internal/mirrors/octocompose-charts.git",
		"codeberg.org/local/charts":     "/srv/mirrors/local.git",
	}

	require.Equal(t, "https://git.internal/mirrors/octocompose-charts.git",
		git.ResolveCloneURL("github.com/octocompose/charts", rules))
	require.Equal(t, "file:///srv/mirrors/local.git",
		git.ResolveCloneURL("codeberg.org/local/charts", rules))
	require.Equal(t, "https://github.com/other/charts.git",
		git.ResolveCloneURL("github.com/other/charts", rules))
}

func TestVersionOrderingAndDiscovery(t *testing.T) {
	vBeta, err := git.ParseVersion("v2.5.4-beta.1/r1")
	require.NoError(t, err)
	vR1, err := git.ParseVersion("v2.5.4/r1")
	require.NoError(t, err)
	vR2, err := git.ParseVersion("v2.5.4/r2")
	require.NoError(t, err)
	vR10, err := git.ParseVersion("v2.5.4/r10")
	require.NoError(t, err)
	vNext, err := git.ParseVersion("v2.19.5/r1")
	require.NoError(t, err)

	require.Equal(t, "v2", vR1.Major())
	require.Less(t, git.CompareVersion(vBeta, vR1), 0)
	require.Less(t, git.CompareVersion(vR1, vR2), 0)
	require.Less(t, git.CompareVersion(vR2, vR10), 0)
	require.Less(t, git.CompareVersion(vR10, vNext), 0)

	// Invalid versions rejected.
	for _, bad := range []string{"", "2.5.4/r1", "v2.5/r1", "v2.5.4+build/r1", "v2.5.4-RC1/r1", "v2.5.4--1/r1", "v2.5.4/r01", "v2.5.4/v1"} {
		_, err := git.ParseVersion(bad)
		require.ErrorIs(t, err, git.ErrInvalidVersion, "bad=%q", bad)
	}

	// DiscoverVersions finds and sorts <semver>/r<N> folders, ignoring non-version dirs.
	base := t.TempDir()
	for _, rel := range []string{
		"v2.19.5/r1",
		"v2.5.4/r10",
		"v2.5.4/r2",
		"v2.5.4/r1",
		"v2.5.4-beta.1/r1",
		"config/nested",
		"v2.5.4/badrev",
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(base, rel), 0o750))
	}

	got, err := git.DiscoverVersions(base)
	require.NoError(t, err)
	require.Equal(t, []git.Version{vBeta, vR1, vR2, vR10, vNext}, got)

	latest, ok := git.LatestRevision(got, "v2.5.4")
	require.True(t, ok)
	require.Equal(t, vR10, latest)

	_, ok = git.LatestRevision(got, "v9.0.0")
	require.False(t, ok)
}

func TestPinsRoundTrip(t *testing.T) {
	cwd := t.TempDir()

	_, err := git.ReadSourcePin(cwd, "github.com/octocompose/charts")
	require.ErrorIs(t, err, git.ErrNotFound)

	pin := git.SourcePin{
		URL:      "https://github.com/octocompose/charts.git",
		Branch:   "main",
		Revision: "a1b2c3d4e5f6789012345678901234567890abcd",
	}
	require.NoError(t, git.WriteSourcePin(cwd, "github.com/octocompose/charts", pin))

	gotPin, err := git.ReadSourcePin(cwd, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, pin, gotPin)

	pinWithHash := pin
	pinWithHash.SignersHash = "1234567890abcdef1234567890abcdef12345678"
	require.NoError(t, git.WriteSourcePin(cwd, "github.com/octocompose/charts", pinWithHash))

	gotPin, err = git.ReadSourcePin(cwd, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, pinWithHash, gotPin)

	listed, err := git.ListSourcePins(cwd)
	require.NoError(t, err)
	require.Equal(t, pinWithHash, listed["github.com/octocompose/charts"])

	_, err = git.ReadTargetVersion(cwd, "default@incus", "github.com/octocompose/charts", "apps/penpot")
	require.ErrorIs(t, err, git.ErrNotFound)

	ver := git.Version{Semver: "v2.19.5", Revision: 1}
	require.NoError(t, git.WriteTargetVersion(cwd, "default@incus", "github.com/octocompose/charts", "apps/penpot", ver))

	gotVer, err := git.ReadTargetVersion(cwd, "default@incus", "github.com/octocompose/charts", "apps/penpot")
	require.NoError(t, err)
	require.Equal(t, ver, gotVer)

	// Writing a version without revision fails.
	require.ErrorIs(t, git.WriteTargetVersion(cwd, "default@incus", "github.com/octocompose/charts", "apps/penpot", git.Version{Semver: "v2.19.5"}), git.ErrInvalidVersion)
}

func TestSyncSparseCheckoutAndDiscoverVersionsAt(t *testing.T) {
	origin := t.TempDir()
	runGitTest(t, origin, "init", "-b", "main")
	runGitTest(t, origin, "config", "user.name", "Test Author")
	runGitTest(t, origin, "config", "user.email", "test@example.com")

	files := map[string]string{
		"cue.mod/module.cue":               `module: "github.com/octocompose/charts"` + "\n",
		"apps/penpot/v2.5.4/r1/chart.cue":  "package penpot\n",
		"apps/penpot/v2.19.5/r1/chart.cue": "package penpot\n",
		"apps/other/v1.0.0/r1/chart.cue":   "package other\n",
	}
	for rel, content := range files {
		p := filepath.Join(origin, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
	runGitTest(t, origin, "add", ".")
	runGitTest(t, origin, "-c", "commit.gpgsign=false", "commit", "-m", "initial")

	cacheDir := t.TempDir()
	repoDir, branch, sha, err := git.Sync(context.Background(), cacheDir, "github.com/octocompose/charts", "file://"+origin, "")
	require.NoError(t, err)
	require.Equal(t, "main", branch)
	require.Len(t, sha, 40)
	require.True(t, git.HasCommit(context.Background(), repoDir, sha))

	treeHash, err := git.TreeHash(context.Background(), repoDir, sha, "apps/penpot")
	require.NoError(t, err)
	require.Len(t, treeHash, 40)

	// DiscoverVersionsAt reads Git tree directly without checking out every app.
	versions, err := git.DiscoverVersionsAt(context.Background(), repoDir, sha, "apps/penpot")
	require.NoError(t, err)
	require.Equal(t, []git.Version{
		{Semver: "v2.5.4", Revision: 1},
		{Semver: "v2.19.5", Revision: 1},
	}, versions)

	// Sparse checkout materializes only cue.mod and requested app version, omitting apps/other.
	require.NoError(t, git.Checkout(context.Background(), repoDir, sha, "apps/penpot/v2.19.5/r1"))
	require.FileExists(t, filepath.Join(repoDir, "cue.mod", "module.cue"))
	require.FileExists(t, filepath.Join(repoDir, "apps", "penpot", "v2.19.5", "r1", "chart.cue"))
	require.NoFileExists(t, filepath.Join(repoDir, "apps", "other", "v1.0.0", "r1", "chart.cue"))

	// Second Sync fetches new commit cleanly.
	p2 := filepath.Join(origin, "apps", "penpot", "v2.19.5", "r2", "chart.cue")
	require.NoError(t, os.MkdirAll(filepath.Dir(p2), 0o750))
	require.NoError(t, os.WriteFile(p2, []byte("package penpot\n"), 0o600))
	runGitTest(t, origin, "add", ".")
	runGitTest(t, origin, "-c", "commit.gpgsign=false", "commit", "-m", "r2")

	_, _, sha2, err := git.Sync(context.Background(), cacheDir, "github.com/octocompose/charts", "file://"+origin, "main")
	require.NoError(t, err)
	require.NotEqual(t, sha, sha2)
}

func TestPlanUpgrade(t *testing.T) {
	v := func(s string) git.Version {
		ver, err := git.ParseVersion(s)
		require.NoError(t, err)
		return ver
	}

	available := []git.Version{
		v("v1.0.0/r1"),
		v("v1.1.0/r1"),
		v("v1.2.0/r1"),
		v("v1.2.0/r2"),
		v("v2.0.0-beta.1/r1"),
		v("v2.0.0/r1"),
		v("v2.3.0/r1"),
		v("v3.0.0/r1"),
		v("v3.1.0-rc.1/r1"),
	}

	t.Run("steps through latest of each intermediate major and skips prereleases", func(t *testing.T) {
		steps, err := git.PlanUpgrade(v("v1.0.0/r1"), available, git.Version{})
		require.NoError(t, err)
		require.Equal(t, []git.Version{v("v1.2.0/r2"), v("v2.3.0/r1"), v("v3.0.0/r1")}, steps)
	})

	t.Run("steps v1.0.0 -> latest v1.x -> v2.0.0 when --to v2.0.0", func(t *testing.T) {
		steps, err := git.PlanUpgrade(v("v1.0.0/r1"), available, git.Version{Semver: "v2.0.0"})
		require.NoError(t, err)
		require.Equal(t, []git.Version{v("v1.2.0/r2"), v("v2.0.0/r1")}, steps)
	})

	t.Run("already at latest v1.x steps directly to v2.0.0", func(t *testing.T) {
		steps, err := git.PlanUpgrade(v("v1.2.0/r2"), available, v("v2.0.0/r1"))
		require.NoError(t, err)
		require.Equal(t, []git.Version{v("v2.0.0/r1")}, steps)
	})

	t.Run("already up to date returns empty plan", func(t *testing.T) {
		steps, err := git.PlanUpgrade(v("v3.0.0/r1"), available, git.Version{})
		require.NoError(t, err)
		require.Empty(t, steps)
	})

	t.Run("explicit prerelease goal is allowed", func(t *testing.T) {
		steps, err := git.PlanUpgrade(v("v3.0.0/r1"), available, v("v3.1.0-rc.1/r1"))
		require.NoError(t, err)
		require.Equal(t, []git.Version{v("v3.1.0-rc.1/r1")}, steps)
	})

	t.Run("downgrade or missing goal fails", func(t *testing.T) {
		_, err := git.PlanUpgrade(v("v2.0.0/r1"), available, v("v1.2.0/r2"))
		require.ErrorIs(t, err, git.ErrInvalidVersion)

		_, err = git.PlanUpgrade(v("v2.0.0/r1"), available, v("v9.0.0/r1"))
		require.ErrorIs(t, err, git.ErrNotFound)
	})
}

func TestDetectModuleRoot(t *testing.T) {
	ctx := context.Background()

	build := func(files map[string]string) (string, string) {
		origin := t.TempDir()
		runGitTest(t, origin, "init", "-b", "main")
		runGitTest(t, origin, "config", "user.name", "Test Author")
		runGitTest(t, origin, "config", "user.email", "test@example.com")
		for rel, content := range files {
			p := filepath.Join(origin, rel)
			require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
			require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
		}
		runGitTest(t, origin, "add", ".")
		runGitTest(t, origin, "-c", "commit.gpgsign=false", "commit", "-m", "initial")
		return origin, runGitTest(t, origin, "rev-parse", "HEAD")
	}

	cacheDir := t.TempDir()
	sync := func(origin string) (string, string) {
		repoDir, _, sha, err := git.Sync(ctx, cacheDir, "example.com/x/y"+filepath.Base(origin), "file://"+origin, "")
		require.NoError(t, err)
		return repoDir, sha
	}

	// Monorepo: cue.mod at the git root -> prefix "".
	monoOrigin, _ := build(map[string]string{
		"cue.mod/module.cue":        "module: \"example.com/x/y\"\n",
		"apps/demo/v1.0.0/r1/c.cue": "package demo\n",
	})
	monoDir, monoSHA := sync(monoOrigin)
	prefix, err := git.DetectModuleRoot(ctx, monoDir, monoSHA)
	require.NoError(t, err)
	require.Equal(t, "", prefix)

	// Vendor repo: module under octo/ -> prefix "octo".
	vendorOrigin, _ := build(map[string]string{
		"README.md":                   "# app\n",
		"octo/cue.mod/module.cue":     "module: \"example.com/x/y/octo\"\n",
		"octo/signers/maint/key1.pub": "ssh-ed25519 AAAAC3Nza test\n",
		"octo/v1.0.0/r1/chart.cue":    "package app\n",
		"octo/v1.1.0/r1/chart.cue":    "package app\n",
	})
	vendorDir, vendorSHA := sync(vendorOrigin)
	prefix, err = git.DetectModuleRoot(ctx, vendorDir, vendorSHA)
	require.NoError(t, err)
	require.Equal(t, "octo", prefix)

	// .octo alias is detected too.
	dotOrigin, _ := build(map[string]string{
		".octo/cue.mod/module.cue": ".octo module\n",
	})
	dotDir, dotSHA := sync(dotOrigin)
	prefix, err = git.DetectModuleRoot(ctx, dotDir, dotSHA)
	require.NoError(t, err)
	require.Equal(t, ".octo", prefix)

	// No module root anywhere -> ErrNotFound.
	bareOrigin, _ := build(map[string]string{
		"README.md": "# nothing here\n",
	})
	bareDir, bareSHA := sync(bareOrigin)
	_, err = git.DetectModuleRoot(ctx, bareDir, bareSHA)
	require.ErrorIs(t, err, git.ErrNotFound)
}

func TestVendorSparseCheckoutAndVersionDiscovery(t *testing.T) {
	ctx := context.Background()
	origin := t.TempDir()
	runGitTest(t, origin, "init", "-b", "main")
	runGitTest(t, origin, "config", "user.name", "Test Author")
	runGitTest(t, origin, "config", "user.email", "test@example.com")

	files := map[string]string{
		"README.md":                   "# vendor app\n",
		"octo/cue.mod/module.cue":     "module: \"example.com/vendor/app/octo\"\n",
		"octo/signers/maint/key1.pub": "ssh-ed25519 AAAAC3Nza test\n",
		"octo/v1.0.0/r1/chart.cue":    "package app\n",
		"octo/v1.1.0/r1/chart.cue":    "package app\n",
	}
	for rel, content := range files {
		p := filepath.Join(origin, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
	runGitTest(t, origin, "add", ".")
	runGitTest(t, origin, "-c", "commit.gpgsign=false", "commit", "-m", "initial")

	cacheDir := t.TempDir()
	repoDir, _, sha, err := git.Sync(ctx, cacheDir, "example.com/vendor/app", "file://"+origin, "")
	require.NoError(t, err)

	prefix, err := git.DetectModuleRoot(ctx, repoDir, sha)
	require.NoError(t, err)
	require.Equal(t, "octo", prefix)

	versions, err := git.DiscoverVersionsAt(ctx, repoDir, sha, prefix)
	require.NoError(t, err)
	require.Equal(t, []git.Version{
		{Semver: "v1.0.0", Revision: 1},
		{Semver: "v1.1.0", Revision: 1},
	}, versions)

	signersHash, err := git.TreeHash(ctx, repoDir, sha, git.PrefixPath(prefix, "signers"))
	require.NoError(t, err)
	require.Len(t, signersHash, 40)

	// Sparse checkout materializes octo/cue.mod, octo/signers, and the pinned
	// version dir only - not the other version.
	require.NoError(t, git.Checkout(ctx, repoDir, sha, "octo/v1.1.0/r1"))
	require.FileExists(t, filepath.Join(repoDir, "octo", "cue.mod", "module.cue"))
	require.FileExists(t, filepath.Join(repoDir, "octo", "signers", "maint", "key1.pub"))
	require.FileExists(t, filepath.Join(repoDir, "octo", "v1.1.0", "r1", "chart.cue"))
	require.NoFileExists(t, filepath.Join(repoDir, "octo", "v1.0.0", "r1", "chart.cue"))
}

func TestPrefixPath(t *testing.T) {
	require.Equal(t, "signers", git.PrefixPath("", "signers"))
	require.Equal(t, "octo/signers", git.PrefixPath("octo", "signers"))
	require.Equal(t, ".octo/v1.0.0/r1", git.PrefixPath(".octo", "/v1.0.0/r1/"))
}
