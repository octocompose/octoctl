package render

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckExampleChartRefs(t *testing.T) {
	const expected = "example.com/team/charts/apps/myapp@v1.0.0/r2"

	t.Run("own ref pinned to own version passes", func(t *testing.T) {
		require.NoError(t, checkExampleChartRefs([]string{expected}, expected))
	})

	t.Run("other repo ref with version passes", func(t *testing.T) {
		require.NoError(t, checkExampleChartRefs([]string{"example.com/other/charts/packages/library/redis@v7.0.0/r1"}, expected))
	})

	t.Run("bare ref is rejected", func(t *testing.T) {
		err := checkExampleChartRefs([]string{"example.com/team/charts/apps/myapp"}, expected)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "bare ref without @<semver>/r<N>")
	})

	t.Run("wrong version on own ref fails", func(t *testing.T) {
		err := checkExampleChartRefs([]string{"example.com/team/charts/apps/myapp@v1.0.0/r1"}, expected)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "references example.com/team/charts/apps/myapp@v1.0.0/r1, expected "+expected)
	})

	t.Run("wrong subpath in same repo fails", func(t *testing.T) {
		err := checkExampleChartRefs([]string{"example.com/team/charts/apps/other@v1.0.0/r2"}, expected)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "references example.com/team/charts/apps/other@v1.0.0/r2, expected "+expected)
	})
}
