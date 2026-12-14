package publish

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateAllAppsNested(t *testing.T) {
	repo := t.TempDir()
	writeChart := func(rel string, body string) {
		dir := filepath.Join(repo, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(dir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "chart.cue"), []byte(body), 0o600))
	}

	// No apps/ directory at all is fine.
	require.NoError(t, validateAllApps(repo, "", nil))

	writeChart("apps/flat/v1.0.0/r1", "package flat\n\nmeta: name: \"flat\"\n")
	require.NoError(t, validateAllApps(repo, "", nil))

	// A broken nested chart must fail and name the full nested release dir.
	writeChart("apps/vendor/nested/v1.0.0/r1", "package nested\n{{{ broken cue\n")
	err := validateAllApps(repo, "", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "apps/vendor/nested/v1.0.0/r1")

	writeChart("apps/vendor/nested/v1.0.0/r1", "package nested\n\nmeta: name: \"nested\"\n")
	require.NoError(t, validateAllApps(repo, "", nil))
}
