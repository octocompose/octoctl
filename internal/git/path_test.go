package git_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/shared"
)

func TestParseChartPath(t *testing.T) {
	tests := []struct {
		rel      string
		wantKind string
		wantDir  string
		wantVer  git.Version
		wantOK   bool
	}{
		{rel: "apps/x/v1.0.0/r1", wantKind: "apps", wantDir: "apps/x", wantVer: git.Version{Semver: "v1.0.0", Revision: 1}, wantOK: true},
		{rel: "apps/vendor/x/v1.0.0/r1", wantKind: "apps", wantDir: "apps/vendor/x", wantVer: git.Version{Semver: "v1.0.0", Revision: 1}, wantOK: true},
		{rel: "apps/a/b/c/v2.5.4/r10", wantKind: "apps", wantDir: "apps/a/b/c", wantVer: git.Version{Semver: "v2.5.4", Revision: 10}, wantOK: true},
		{rel: "apps/x/v1.0.0/r1/examples/y/compose.yaml", wantKind: "apps", wantDir: "apps/x", wantVer: git.Version{Semver: "v1.0.0", Revision: 1}, wantOK: true},
		{rel: "apps/vendor/x/v2.0.0-beta.1/r2/extensions/y/a.cue", wantKind: "apps", wantDir: "apps/vendor/x", wantVer: git.Version{Semver: "v2.0.0-beta.1", Revision: 2}, wantOK: true},
		{rel: "packages/library/apps-like/v1.0.0/r1", wantKind: "library", wantDir: "packages/library/apps-like", wantVer: git.Version{Semver: "v1.0.0", Revision: 1}, wantOK: true},
		{rel: "packages/media/jellyfin/v1.0.0/r1", wantKind: "media", wantDir: "packages/media/jellyfin", wantVer: git.Version{Semver: "v1.0.0", Revision: 1}, wantOK: true},
		{rel: "packages/library/db/postgres/v16.9.0/r2", wantKind: "library", wantDir: "packages/library/db/postgres", wantVer: git.Version{Semver: "v16.9.0", Revision: 2}, wantOK: true},
		{rel: "packages/library/postgres/v15/postgres.cue", wantOK: false},
		{rel: "packages/library/vendor/postgres/v15/postgres.cue", wantOK: false},
		{rel: "library/postgres/v15/postgres.cue", wantOK: false},
		{rel: "apps/x", wantOK: false},
		{rel: "apps/x/v1.0.0", wantOK: false},
		{rel: "apps/x/v1.0.0/foo", wantOK: false},
		{rel: "apps/x/not-semver/r1", wantOK: false},
		{rel: "foo/x/v1.0.0/r1", wantOK: false},
		{rel: "signers/x/v1.0.0/r1", wantOK: false},
		{rel: "", wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.rel, func(t *testing.T) {
			kind, chartDir, ver, ok := git.ParseChartPath(tc.rel)
			require.Equal(t, tc.wantOK, ok)
			if !tc.wantOK {
				return
			}
			require.Equal(t, tc.wantKind, kind)
			require.Equal(t, tc.wantDir, chartDir)
			require.Equal(t, tc.wantVer, ver)
		})
	}
}

func TestChartVersionPathRoundTrip(t *testing.T) {
	tests := []struct {
		kind     string
		kindDir  string
		chartDir string
		ver      git.Version
	}{
		{kind: "apps", kindDir: shared.AppsDir, chartDir: "x", ver: git.Version{Semver: "v1.0.0", Revision: 1}},
		{kind: "apps", kindDir: shared.AppsDir, chartDir: "vendor/x", ver: git.Version{Semver: "v2.5.4", Revision: 10}},
		{kind: "library", kindDir: shared.PackagesDir + "/library", chartDir: "postgres", ver: git.Version{Semver: "v15.3.0", Revision: 2}},
		{kind: "media", kindDir: shared.PackagesDir + "/media", chartDir: "jellyfin", ver: git.Version{Semver: "v1.0.0", Revision: 1}},
	}

	for _, tc := range tests {
		p := shared.ChartVersionPath(tc.kindDir, tc.chartDir, tc.ver)
		kind, chartDir, ver, ok := git.ParseChartPath(p)
		require.True(t, ok, "ParseChartPath(%q) failed", p)
		require.Equal(t, tc.kind, kind)
		require.Equal(t, tc.kindDir+"/"+tc.chartDir, chartDir)
		require.Equal(t, tc.ver, ver)
	}
}
