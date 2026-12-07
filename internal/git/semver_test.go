package git_test

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/testutil"
)

func TestParseVersionSubReleasesAndErrors(t *testing.T) {
	valid := []struct {
		raw     string
		wantSem string
		wantRev int
		wantStr string
		wantMaj string
	}{
		{raw: "v1.0.0", wantSem: "v1.0.0", wantRev: 0, wantStr: "v1.0.0", wantMaj: "v1"},
		{raw: "v1.0.0/r1", wantSem: "v1.0.0", wantRev: 1, wantStr: "v1.0.0/r1", wantMaj: "v1"},
		{raw: "v1.0.0/r2", wantSem: "v1.0.0", wantRev: 2, wantStr: "v1.0.0/r2", wantMaj: "v1"},
		{raw: "v1.0.0/r3", wantSem: "v1.0.0", wantRev: 3, wantStr: "v1.0.0/r3", wantMaj: "v1"},
		{raw: "v1.1.0/r10", wantSem: "v1.1.0", wantRev: 10, wantStr: "v1.1.0/r10", wantMaj: "v1"},
		{raw: "v2.0.0-beta.1/r2", wantSem: "v2.0.0-beta.1", wantRev: 2, wantStr: "v2.0.0-beta.1/r2", wantMaj: "v2"},
		{raw: " v0.1.0-alpha.1/r3 ", wantSem: "v0.1.0-alpha.1", wantRev: 3, wantStr: "v0.1.0-alpha.1/r3", wantMaj: "v0"},
	}

	for _, tc := range valid {
		t.Run("valid/"+tc.raw, func(t *testing.T) {
			v, err := git.ParseVersion(tc.raw)
			require.NoError(t, err)
			require.Equal(t, tc.wantSem, v.Semver)
			require.Equal(t, tc.wantRev, v.Revision)
			require.Equal(t, tc.wantStr, v.String())
			require.Equal(t, tc.wantMaj, v.Major())
		})
	}

	invalid := []string{
		"",
		"   ",
		"1.0.0/r2",
		"v1/r2",
		"v1.0/r2",
		"v1.0.0/",
		"v1.0.0/r0",
		"v1.0.0/r01",
		"v1.0.0/r02",
		"v1.0.0/r-2",
		"v1.0.0/R2",
		"v1.0.0/r2/extra",
		"v1.0.0+build.1/r2",
		"v1.0.0-BETA.1/r2",
		"v1.0.0--1/r2",
	}

	for _, raw := range invalid {
		t.Run("invalid/"+raw, func(t *testing.T) {
			_, err := git.ParseVersion(raw)
			require.ErrorIs(t, err, git.ErrInvalidVersion)
		})
	}
}

func TestCompareVersionSubReleases(t *testing.T) {
	ordered := []string{
		"v1.0.0-alpha.1/r1",
		"v1.0.0-alpha.1/r2",
		"v1.0.0-alpha.2/r1",
		"v1.0.0-beta.1/r1",
		"v1.0.0-beta.1/r2",
		"v1.0.0-beta.1/r10",
		"v1.0.0/r1",
		"v1.0.0/r2",
		"v1.0.0/r3",
		"v1.0.0/r9",
		"v1.0.0/r10",
		"v1.0.0/r20",
		"v1.1.0/r1",
		"v1.1.0/r2",
		"v1.1.0/r10",
		"v2.0.0-beta.1/r1",
		"v2.0.0-beta.1/r2",
		"v2.0.0/r1",
		"v2.0.0/r2",
		"v2.0.0/r3",
	}

	parsed := make([]git.Version, 0, len(ordered))
	for _, s := range ordered {
		v, err := git.ParseVersion(s)
		require.NoError(t, err)
		parsed = append(parsed, v)
	}

	for i := range parsed {
		require.Equal(t, 0, git.CompareVersion(parsed[i], parsed[i]))
		for j := i + 1; j < len(parsed); j++ {
			require.Less(t, git.CompareVersion(parsed[i], parsed[j]), 0, "%s should be < %s", parsed[i], parsed[j])
			require.Greater(t, git.CompareVersion(parsed[j], parsed[i]), 0, "%s should be > %s", parsed[j], parsed[i])
		}
	}

	// Sorting reversed order restores exact SemVer + numeric r<N> ordering.
	shuffled := slices.Clone(parsed)
	slices.Reverse(shuffled)
	slices.SortFunc(shuffled, git.CompareVersion)
	require.Equal(t, parsed, shuffled)
}

func TestChartsRepoFixtureDiscoveryAndResolution(t *testing.T) {
	wantDemo := []git.Version{
		{Semver: "v1.0.0", Revision: 1},
		{Semver: "v1.0.0", Revision: 2},
		{Semver: "v1.0.0", Revision: 3},
		{Semver: "v1.1.0", Revision: 1},
		{Semver: "v1.1.0", Revision: 2},
		{Semver: "v1.1.0", Revision: 10},
		{Semver: "v2.0.0-beta.1", Revision: 1},
		{Semver: "v2.0.0-beta.1", Revision: 2},
		{Semver: "v2.0.0", Revision: 1},
		{Semver: "v2.0.0", Revision: 2},
		{Semver: "v2.0.0", Revision: 3},
	}
	wantPostgres := []git.Version{
		{Semver: "v15.8.0", Revision: 1},
		{Semver: "v15.8.0", Revision: 2},
		{Semver: "v15.8.0", Revision: 3},
	}

	// Filesystem discovery directly on test/fixtures/charts-repo.
	demoDir := testutil.Fixture(t, "charts-repo", "apps", "demo")
	gotDemo, err := git.DiscoverVersions(demoDir)
	require.NoError(t, err)
	require.Equal(t, wantDemo, gotDemo)

	pgDir := testutil.Fixture(t, "charts-repo", "packages", "postgres")
	gotPG, err := git.DiscoverVersions(pgDir)
	require.NoError(t, err)
	require.Equal(t, wantPostgres, gotPG)

	// LatestRevision picks highest numeric r<N> for each semver track.
	latestCases := []struct {
		semver string
		want   git.Version
	}{
		{semver: "v1.0.0", want: git.Version{Semver: "v1.0.0", Revision: 3}},
		{semver: "v1.1.0", want: git.Version{Semver: "v1.1.0", Revision: 10}},
		{semver: "v2.0.0-beta.1", want: git.Version{Semver: "v2.0.0-beta.1", Revision: 2}},
		{semver: "v2.0.0", want: git.Version{Semver: "v2.0.0", Revision: 3}},
	}
	for _, tc := range latestCases {
		got, ok := git.LatestRevision(gotDemo, tc.semver)
		require.True(t, ok, "semver=%s", tc.semver)
		require.Equal(t, tc.want, got)
	}
	_, ok := git.LatestRevision(gotDemo, "v3.0.0")
	require.False(t, ok)

	gotPGLatest, ok := git.LatestRevision(gotPG, "v15.8.0")
	require.True(t, ok)
	require.Equal(t, git.Version{Semver: "v15.8.0", Revision: 3}, gotPGLatest)

	// Git tree discovery via blobless sparse clone matches filesystem discovery.
	originDir, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	cacheDir := t.TempDir()
	repoDir, _, sha, err := git.Sync(context.Background(), cacheDir, "example.com/team/charts", "file://"+originDir, "")
	require.NoError(t, err)

	gotDemoAt, err := git.DiscoverVersionsAt(context.Background(), repoDir, sha, "apps/demo")
	require.NoError(t, err)
	require.Equal(t, wantDemo, gotDemoAt)

	gotPGAt, err := git.DiscoverVersionsAt(context.Background(), repoDir, sha, "packages/postgres")
	require.NoError(t, err)
	require.Equal(t, wantPostgres, gotPGAt)
}

func TestPlanUpgradeSubReleases(t *testing.T) {
	demoDir := testutil.Fixture(t, "charts-repo", "apps", "demo")
	available, err := git.DiscoverVersions(demoDir)
	require.NoError(t, err)

	// Reverse input to verify PlanUpgrade sorts independently of caller order.
	unsorted := slices.Clone(available)
	slices.Reverse(unsorted)

	mustVer := func(s string) git.Version {
		if s == "" {
			return git.Version{}
		}
		v, parseErr := git.ParseVersion(s)
		require.NoError(t, parseErr)
		return v
	}

	cases := []struct {
		name    string
		current string
		goal    string
		want    []string
		wantErr error
	}{
		{
			name:    "same semver explicit r2",
			current: "v1.0.0/r1",
			goal:    "v1.0.0/r2",
			want:    []string{"v1.0.0/r2"},
		},
		{
			name:    "same semver auto-resolves to latest r3",
			current: "v1.0.0/r1",
			goal:    "v1.0.0",
			want:    []string{"v1.0.0/r3"},
		},
		{
			name:    "same semver from r2 to latest r3",
			current: "v1.0.0/r2",
			goal:    "v1.0.0",
			want:    []string{"v1.0.0/r3"},
		},
		{
			name:    "already at latest sub-release of requested semver",
			current: "v1.0.0/r3",
			goal:    "v1.0.0",
			want:    nil,
		},
		{
			name:    "minor upgrade resolves numeric r10 over r2",
			current: "v1.0.0/r1",
			goal:    "v1.1.0",
			want:    []string{"v1.1.0/r10"},
		},
		{
			name:    "same semver r2 to numeric r10",
			current: "v1.1.0/r2",
			goal:    "v1.1.0",
			want:    []string{"v1.1.0/r10"},
		},
		{
			name:    "default upgrade steps through latest r<N> of each major and skips prereleases",
			current: "v1.0.0/r1",
			goal:    "",
			want:    []string{"v1.1.0/r10", "v2.0.0/r3"},
		},
		{
			name:    "goal without revision resolves to latest r3 across major boundary",
			current: "v1.0.0/r1",
			goal:    "v2.0.0",
			want:    []string{"v1.1.0/r10", "v2.0.0/r3"},
		},
		{
			name:    "goal with explicit r2 stops at r2 after stepping through v1 latest r10",
			current: "v1.0.0/r1",
			goal:    "v2.0.0/r2",
			want:    []string{"v1.1.0/r10", "v2.0.0/r2"},
		},
		{
			name:    "already at latest v1.x steps directly to v2.0.0/r2",
			current: "v1.1.0/r10",
			goal:    "v2.0.0/r2",
			want:    []string{"v2.0.0/r2"},
		},
		{
			name:    "same major sub-release bump v2.0.0/r1 to r3",
			current: "v2.0.0/r1",
			goal:    "",
			want:    []string{"v2.0.0/r3"},
		},
		{
			name:    "same major explicit r2 to r3",
			current: "v2.0.0/r2",
			goal:    "v2.0.0/r3",
			want:    []string{"v2.0.0/r3"},
		},
		{
			name:    "already at overall latest r3",
			current: "v2.0.0/r3",
			goal:    "",
			want:    nil,
		},
		{
			name:    "prerelease sub-release resolves to latest r2",
			current: "v2.0.0-beta.1/r1",
			goal:    "v2.0.0-beta.1",
			want:    []string{"v2.0.0-beta.1/r2"},
		},
		{
			name:    "prerelease graduates to latest stable r3",
			current: "v2.0.0-beta.1/r1",
			goal:    "",
			want:    []string{"v2.0.0/r3"},
		},
		{
			name:    "explicit prerelease goal without revision resolves to prerelease r2",
			current: "v1.0.0/r1",
			goal:    "v2.0.0-beta.1",
			want:    []string{"v1.1.0/r10", "v2.0.0-beta.1/r2"},
		},
		{
			name:    "same semver revision downgrade rejected",
			current: "v1.0.0/r3",
			goal:    "v1.0.0/r2",
			wantErr: git.ErrInvalidVersion,
		},
		{
			name:    "numeric revision downgrade r10 to r2 rejected",
			current: "v1.1.0/r10",
			goal:    "v1.1.0/r2",
			wantErr: git.ErrInvalidVersion,
		},
		{
			name:    "prerelease revision downgrade rejected",
			current: "v2.0.0-beta.1/r2",
			goal:    "v2.0.0-beta.1/r1",
			wantErr: git.ErrInvalidVersion,
		},
		{
			name:    "missing sub-release rejected",
			current: "v1.0.0/r1",
			goal:    "v1.0.0/r99",
			wantErr: git.ErrNotFound,
		},
		{
			name:    "missing semver rejected",
			current: "v1.0.0/r1",
			goal:    "v3.0.0",
			wantErr: git.ErrNotFound,
		},
		{
			name:    "current version missing revision rejected",
			current: "v1.0.0",
			goal:    "v1.0.0/r2",
			wantErr: git.ErrInvalidVersion,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps, planErr := git.PlanUpgrade(mustVer(tc.current), unsorted, mustVer(tc.goal))
			if tc.wantErr != nil {
				require.ErrorIs(t, planErr, tc.wantErr)
				return
			}
			require.NoError(t, planErr)

			var got []string
			for _, s := range steps {
				got = append(got, s.String())
			}
			require.Equal(t, tc.want, got)
		})
	}
}
