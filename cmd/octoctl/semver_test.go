package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/testutil"
	"github.com/octocompose/octoctl/internal/trust"
)

func TestOctoInitSemverSubReleaseResolution(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")

	repoDir, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      example.com/team/charts: "+repoDir+"\n"), 0o600))
	cacheDir := t.TempDir()

	cases := []struct {
		name      string
		chartRef  string
		wantVer   string
		wantImage string
		wantErr   error
	}{
		{
			name:      "semver without revision resolves to latest r3",
			chartRef:  "example.com/team/charts/apps/demo@v1.0.0",
			wantVer:   "v1.0.0/r3",
			wantImage: "docker.io/library/nginx:1.27.2",
		},
		{
			name:      "explicit r2 pins r2 even when r3 exists",
			chartRef:  "example.com/team/charts/apps/demo@v1.0.0/r2",
			wantVer:   "v1.0.0/r2",
			wantImage: "docker.io/library/nginx:1.27.1",
		},
		{
			name:      "semver without revision resolves numeric r10 over r2",
			chartRef:  "example.com/team/charts/apps/demo@v1.1.0",
			wantVer:   "v1.1.0/r10",
			wantImage: "docker.io/library/nginx:1.27.10",
		},
		{
			name:      "prerelease without revision resolves to latest prerelease r2",
			chartRef:  "example.com/team/charts/apps/demo@v2.0.0-beta.1",
			wantVer:   "v2.0.0-beta.1/r2",
			wantImage: "docker.io/library/nginx:2.0.0-beta.1-r2",
		},
		{
			name:      "unversioned ref resolves to overall latest v2.0.0/r3",
			chartRef:  "example.com/team/charts/apps/demo",
			wantVer:   "v2.0.0/r3",
			wantImage: "docker.io/library/nginx:2.0.0-r3",
		},
		{
			name:     "missing semver returns ErrNotFound",
			chartRef: "example.com/team/charts/apps/demo@v9.0.0",
			wantErr:  git.ErrNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deployDir := filepath.Join(t.TempDir(), "stack")
			answers := strings.Join([]string{
				"demo-stack",
				"incus",
				"https://demo.example.com",
			}, "\n") + "\n"

			var out, errBuf bytes.Buffer
			eng := octo.NewEngine(t.TempDir(), []string{
				"octo", "init", "--yes", "--format", "yaml", "--cache-dir", cacheDir,
				tc.chartRef, deployDir,
			})
			eng.GlobalConfigPath = globalCfg
			eng.In = strings.NewReader(answers)
			eng.Out = &out
			eng.Err = &errBuf

			err := run(context.Background(), eng)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err, "stderr: %s", errBuf.String())

			pinnedVer, err := git.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo")
			require.NoError(t, err)
			require.Equal(t, tc.wantVer, pinnedVer.String())

			// Verify config show renders the exact sub-release image.
			t.Setenv("XDG_CACHE_HOME", cacheDir)
			var showOut, showErr bytes.Buffer
			showEng := octo.NewEngine(deployDir, []string{"octo", "config", "show", "--target", "default@incus"})
			showEng.GlobalConfigPath = globalCfg
			showEng.Out = &showOut
			showEng.Err = &showErr
			require.NoError(t, run(context.Background(), showEng), "stderr: %s", showErr.String())
			require.Contains(t, showOut.String(), tc.wantImage)
		})
	}
}

func TestOctoUpgradeSemverSubReleaseResolution(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	repoDir, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	headRev := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

	deployDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: demo-stack
x-octocompose:
  charts:
    - chart: example.com/team/charts/apps/demo
      values:
        public_uri: https://demo.example.com
  octoctl:
    repos:
      rewrite:
        example.com/team/charts: `+repoDir+`
`), 0o600))
	require.NoError(t, git.WriteSourcePin(deployDir, "example.com/team/charts", git.SourcePin{
		URL:      "https://example.com/team/charts.git",
		Branch:   "main",
		Revision: headRev,
	}))
	require.NoError(t, git.WriteTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo",
		git.Version{Semver: "v1.0.0", Revision: 1}))

	signers, err := trust.LoadSigners(filepath.Join(repoDir, "signers"))
	require.NoError(t, err)
	require.NoError(t, trust.ReplaceSigners(trust.SignersDir(deployDir, "example.com/team/charts"), signers))

	binDir := t.TempDir()
	callLog := filepath.Join(deployDir, "engine.log")
	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
img=""
if [ "$1" = "-f" ] && [ -f "$2" ]; then
  img=$(grep 'nginx:' "$2" | head -n 1 | tr -d ' ')
fi
printf '%s | %s\n' "$*" "$img" >> "`+callLog+`"
`)
	origPath, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+origPath)

	cacheDir := t.TempDir()
	runUpgrade := func(args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(deployDir, append([]string{"octo", "upgrade", "--cache-dir", cacheDir}, args...))
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		runErr := run(context.Background(), eng)
		return out.String(), runErr
	}

	// Dry-run default steps through latest r<N> per major (r10 for v1, r3 for v2) and skips beta.
	out, err := runUpgrade("--dry-run")
	require.NoError(t, err)
	require.Equal(t, "upgrade plan (default@incus): v1.0.0/r1 -> v1.1.0/r10 -> v2.0.0/r3\n", out)

	// Dry-run --to v2.0.0/r2 stops at r2 after stepping through v1.1.0/r10.
	out, err = runUpgrade("--dry-run", "--to", "v2.0.0/r2")
	require.NoError(t, err)
	require.Equal(t, "upgrade plan (default@incus): v1.0.0/r1 -> v1.1.0/r10 -> v2.0.0/r2\n", out)

	// Step 1: upgrade within same semver to explicit r2.
	out, err = runUpgrade("--to", "v1.0.0/r2")
	require.NoError(t, err)
	require.Contains(t, out, "upgraded default@incus to v1.0.0/r2")

	// Step 2: upgrade within same semver without revision -> resolves to r3.
	out, err = runUpgrade("--to", "v1.0.0")
	require.NoError(t, err)
	require.Contains(t, out, "upgraded default@incus to v1.0.0/r3")

	// Downgrade within same semver (r3 -> r2) is rejected and leaves pin at r3.
	_, err = runUpgrade("--to", "v1.0.0/r2")
	require.ErrorIs(t, err, git.ErrInvalidVersion)
	pinnedVer, err := git.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r3", pinnedVer.String())

	// Step 3: upgrade to v1.1.0 without revision -> resolves to numeric r10.
	out, err = runUpgrade("--to", "v1.1.0")
	require.NoError(t, err)
	require.Contains(t, out, "upgraded default@incus to v1.1.0/r10")

	// Step 4: default upgrade crosses to v2.0.0/r3 (skipping v2.0.0-beta.1/r1..r2).
	out, err = runUpgrade()
	require.NoError(t, err)
	require.Contains(t, out, "upgraded default@incus to v2.0.0/r3")

	// Already up to date at v2.0.0/r3.
	out, err = runUpgrade()
	require.NoError(t, err)
	require.Contains(t, out, "already up to date (default@incus: v2.0.0/r3)")

	// Confirm the engine rendered each exact sub-release image in order (each
	// upgrade invocation creates one pre-upgrade backup before up).
	logBytes, err := os.ReadFile(callLog)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	require.Len(t, lines, 8)
	require.Contains(t, lines[0], "backup create --name default@incus-")
	require.Contains(t, lines[1], "up -d --remove-orphans")
	require.Contains(t, lines[1], "image:docker.io/library/nginx:1.27.1")
	require.Contains(t, lines[2], "backup create --name default@incus-")
	require.Contains(t, lines[3], "up -d --remove-orphans")
	require.Contains(t, lines[3], "image:docker.io/library/nginx:1.27.2")
	require.Contains(t, lines[4], "backup create --name default@incus-")
	require.Contains(t, lines[5], "up -d --remove-orphans")
	require.Contains(t, lines[5], "image:docker.io/library/nginx:1.27.10")
	require.Contains(t, lines[6], "backup create --name default@incus-")
	require.Contains(t, lines[7], "up -d --remove-orphans")
	require.Contains(t, lines[7], "image:docker.io/library/nginx:2.0.0-r3")
}
