package shared_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/shared"
)

// The hosts do not exist, so any network lookup fails.
func TestResolvePinnedRefStaysOffline(t *testing.T) {
	cwd := t.TempDir()
	pin := shared.SourcePin{URL: "https://github.com/o/charts.git", Branch: "v1", Revision: "0123456789012345678901234567890123456789", SignersHash: "abc"}
	pin.Aliases = []string{"charts.invalid", "charts.invalid/v1"}
	require.NoError(t, shared.WriteSourcePin(cwd, "github.com/o/charts", pin))
	pin.Aliases = nil
	require.NoError(t, shared.WriteSourcePin(cwd, "git.invalid/o/charts", pin))

	for raw, want := range map[string]shared.Ref{
		"charts.invalid/v1/apps/demo@v1.0.0/r2": {Repo: "github.com/o/charts", Subpath: "apps/demo", Version: shared.Version{Semver: "v1.0.0", Revision: 2}},
		"charts.invalid/v10/x":                  {Repo: "github.com/o/charts", Subpath: "v10/x"},
		"git.invalid/o/charts/apps/demo":        {Repo: "git.invalid/o/charts", Subpath: "apps/demo"},
	} {
		got, err := shared.ResolvePinnedRef(t.Context(), cwd, raw, nil)
		require.NoError(t, err, raw)
		require.Equal(t, want.Repo, got.Repo, raw)
		require.Equal(t, want.Subpath, got.Subpath, raw)
		require.Equal(t, want.Version, got.Version, raw)
	}

	_, err := shared.ResolvePinnedRef(t.Context(), cwd, "other.invalid/o/charts/apps/demo", nil)
	require.Error(t, err)
}
