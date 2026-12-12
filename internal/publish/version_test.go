package publish

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
)

// writeLibraryModule creates a charts module with one library package and
// returns the package dir.
func writeLibraryModule(t *testing.T, root string) string {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Join(root, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "cue.mod", "module.cue"), []byte("module: \"example.com/team/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))

	pkgDir := filepath.Join(root, "packages", "library", "redis")
	require.NoError(t, os.MkdirAll(filepath.Join(pkgDir, "v7.4.0", "r1"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(pkgDir, "v7.4.0", "r1", "version.cue"), []byte(`package ver

#Service: {
	image:   *"docker.io/library/redis:7.4.0" | string
	restart: *"always" | string
	...
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(pkgDir, "package.cue"), []byte(`package pkg

import v7 "example.com/team/charts/packages/library/redis/v7.4.0/r1:ver"

tags: {
	"v7":     v7.#Service
	"latest": v7.#Service
}
`), 0o600))

	return pkgDir
}

// A library version dir copied to a sibling revision keeps the file
// byte-identical (the semver rewrite only runs when the semver changes) and
// leaves the source revision alone.
func TestChartVersionLibraryRevisionCopy(t *testing.T) {
	root := t.TempDir()
	pkgDir := writeLibraryModule(t, root)

	var out strings.Builder
	eng := octo.NewEngine(root, nil)
	eng.Out = &out
	err := ChartVersion(context.Background(), eng, VersionOptions{
		FromDir: filepath.Join(pkgDir, "v7.4.0", "r1"),
		NewVer:  "r2",
	})
	require.NoError(t, err)

	versionCue, readErr := os.ReadFile(filepath.Join(pkgDir, "v7.4.0", "r1", "version.cue"))
	require.NoError(t, readErr)

	r2, readErr := os.ReadFile(filepath.Join(pkgDir, "v7.4.0", "r2", "version.cue"))
	require.NoError(t, readErr)
	assert.Equal(t, string(versionCue), string(r2))

	r1, readErr := os.ReadFile(filepath.Join(pkgDir, "v7.4.0", "r1", "version.cue"))
	require.NoError(t, readErr)
	assert.Equal(t, string(versionCue), string(r1))
	assert.NoDirExists(t, filepath.Join(pkgDir, "v7.4.0", "r3"))
}
