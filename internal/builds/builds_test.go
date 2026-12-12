package builds_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/builds"
)

const target = "default@incus"

func writeBuild(t *testing.T, dir string, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "demo"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "demo", "compose.yaml"), []byte(content), 0o600))
}

func readBuild(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "demo", "compose.yaml"))
	require.NoError(t, err)

	return string(data)
}

func TestStageCreatesAnEmptyStagingDir(t *testing.T) {
	cwd := t.TempDir()

	staging, err := builds.Stage(cwd, target)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(cwd, "builds", target+".new"), staging)

	entries, err := os.ReadDir(staging)
	require.NoError(t, err)
	require.Empty(t, entries)

	// A leftover staged build is thrown away, never reused.
	writeBuild(t, staging, "name: stale\n")
	staging, err = builds.Stage(cwd, target)
	require.NoError(t, err)
	entries, err = os.ReadDir(staging)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestSwapPromotesTheStagedBuildAndDropsThePrevious(t *testing.T) {
	cwd := t.TempDir()
	live := builds.Path(cwd, target)
	writeBuild(t, live, "name: live\n")

	staging, err := builds.Stage(cwd, target)
	require.NoError(t, err)
	writeBuild(t, staging, "name: staged\n")

	require.NoError(t, builds.Swap(cwd, target))
	require.Equal(t, "name: staged\n", readBuild(t, live))
	require.NoDirExists(t, staging)
	require.NoDirExists(t, live+".old")
}

func TestSwapWithoutALiveBuildSkipsTheOldRename(t *testing.T) {
	cwd := t.TempDir()
	live := builds.Path(cwd, target)

	staging, err := builds.Stage(cwd, target)
	require.NoError(t, err)
	writeBuild(t, staging, "name: first\n")

	require.NoError(t, builds.Swap(cwd, target))
	require.Equal(t, "name: first\n", readBuild(t, live))
	require.NoDirExists(t, live+".old")
}

func TestFailReplacesAnOlderKeptBuild(t *testing.T) {
	cwd := t.TempDir()
	live := builds.Path(cwd, target)
	writeBuild(t, live+".failed", "name: older\n")

	staging, err := builds.Stage(cwd, target)
	require.NoError(t, err)
	writeBuild(t, staging, "name: failed\n")

	kept, err := builds.Fail(cwd, target)
	require.NoError(t, err)
	require.Equal(t, live+".failed", kept)
	require.Equal(t, "name: failed\n", readBuild(t, kept))
	require.NoDirExists(t, staging)
}

func TestRecoverRepairsEveryTransientState(t *testing.T) {
	cases := []struct {
		name     string
		live     string
		old      string
		staged   string
		wantLive string
	}{
		{name: "during the render", live: "name: live\n", staged: "name: partial\n", wantLive: "name: live\n"},
		{name: "between the two renames", old: "name: previous\n", staged: "name: partial\n", wantLive: "name: previous\n"},
		{name: "between the two renames with a complete staged build", old: "name: previous\n", staged: "name: staged\n", wantLive: "name: previous\n"},
		{name: "after the swap", live: "name: staged\n", old: "name: previous\n", wantLive: "name: staged\n"},
		{name: "no live build yet", wantLive: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			live := builds.Path(cwd, target)
			if tc.live != "" {
				writeBuild(t, live, tc.live)
			}
			if tc.old != "" {
				writeBuild(t, live+".old", tc.old)
			}
			if tc.staged != "" {
				writeBuild(t, live+".new", tc.staged)
			}

			require.NoError(t, builds.Recover(cwd, target))
			require.DirExists(t, live)
			require.NoDirExists(t, live+".new")
			require.NoDirExists(t, live+".old")
			if tc.wantLive == "" {
				entries, err := os.ReadDir(live)
				require.NoError(t, err)
				require.Empty(t, entries)
				return
			}
			require.Equal(t, tc.wantLive, readBuild(t, live))
		})
	}
}

func TestRecoverLeavesKeptBuildsAlone(t *testing.T) {
	cwd := t.TempDir()
	live := builds.Path(cwd, target)
	writeBuild(t, live, "name: live\n")
	writeBuild(t, live+".failed", "name: failed\n")
	writeBuild(t, live+".old", "name: previous\n")
	writeBuild(t, live+".new", "name: staged\n")

	require.NoError(t, builds.Recover(cwd, target))
	require.Equal(t, "name: failed\n", readBuild(t, live+".failed"))
	require.Equal(t, "name: live\n", readBuild(t, live))
	require.NoDirExists(t, live+".old")
	require.NoDirExists(t, live+".new")

	staging, err := builds.Stage(cwd, target)
	require.NoError(t, err)
	require.DirExists(t, staging)
	require.Equal(t, "name: live\n", readBuild(t, live))
	require.Equal(t, "name: failed\n", readBuild(t, live+".failed"))
}
