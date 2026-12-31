package verify

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octo/progress"

	"github.com/octocompose/octoctl/internal/octo"
)

// setupVerifyModule creates a module with one app version and one library
// package (package.cue plus a version dir) and returns the module root.
func setupVerifyModule(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "cue.mod", "module.cue"), []byte("module: \"example.com/team/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))

	appDir := filepath.Join(root, "apps", "demo", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(appDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(appDir, "chart.cue"), []byte("package demo\n\nmeta: name: \"demo\"\n"), 0o600))

	pkgDir := filepath.Join(root, "packages", "library", "postgres")
	require.NoError(t, os.MkdirAll(filepath.Join(pkgDir, "v15.8.0", "r1"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(pkgDir, "v15.8.0", "r1", "version.cue"), []byte(`package ver

#Service: {
	image:   *"docker.io/library/postgres:15.8" | string
	...
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(pkgDir, "package.cue"), []byte(`package pkg

import v15 "example.com/team/charts/packages/library/postgres/v15.8.0/r1:ver"

tags: "v15": v15.#Service
`), 0o600))

	return root
}

// runLocalDir runs LocalDir with plain progress and returns stderr, where all
// of its output goes.
func runLocalDir(t *testing.T, dir string) (string, error) {
	t.Helper()

	var errBuf bytes.Buffer
	eng := octo.NewEngine(t.TempDir(), nil)
	eng.Progress = progress.Plain(&errBuf)
	err := LocalDir(eng, dir)
	return errBuf.String(), err
}

func TestLocalDirCountsAppsAndPackageVersions(t *testing.T) {
	dir := setupVerifyModule(t)

	// A package under another kind and deeper than <kind>/<name> counts too.
	pkgDir := filepath.Join(dir, "packages", "media", "db", "jellyfin")
	require.NoError(t, os.MkdirAll(filepath.Join(pkgDir, "v1.0.0", "r1"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(pkgDir, "v1.0.0", "r1", "version.cue"), []byte(`package ver

#Service: {
	image: *"docker.io/jellyfin/jellyfin:10.9" | string
	...
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(pkgDir, "package.cue"), []byte(`package pkg

import v1 "example.com/team/charts/packages/media/db/jellyfin/v1.0.0/r1:ver"

tags: "v1": v1.#Service
`), 0o600))

	errOut, err := runLocalDir(t, dir)
	require.NoError(t, err)
	assert.Contains(t, errOut, "module Clean")
	assert.Contains(t, errOut, "charts 1 valid")
	assert.Contains(t, errOut, "packages 2 valid")
}

func TestLocalDirLibraryStructuralRejections(t *testing.T) {
	tests := []struct {
		name    string
		breakFn func(t *testing.T, root string)
		wantErr string
	}{
		{
			name: "version file declaring pkg with no tag pointing at it",
			breakFn: func(t *testing.T, root string) {
				verDir := filepath.Join(root, "packages", "library", "postgres", "v16.0.0", "r1")
				require.NoError(t, os.MkdirAll(verDir, 0o750))
				require.NoError(t, os.WriteFile(filepath.Join(verDir, "version.cue"), []byte("package pkg\n\n#Service: {}\n"), 0o600))
			},
			wantErr: `declares package "pkg", expected "ver"`,
		},
		{
			name: "manifest declaring another package name",
			breakFn: func(t *testing.T, root string) {
				manifest := filepath.Join(root, "packages", "library", "postgres", "package.cue")
				body, err := os.ReadFile(manifest)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(manifest, bytes.Replace(body, []byte("package pkg"), []byte("package manifest"), 1), 0o600))
			},
			wantErr: `declares package "manifest", expected "pkg"`,
		},
		{
			name: "version dir without r<N> children",
			breakFn: func(t *testing.T, root string) {
				stray := filepath.Join(root, "packages", "library", "postgres", "v16.0.0")
				require.NoError(t, os.MkdirAll(stray, 0o750))
				require.NoError(t, os.WriteFile(filepath.Join(stray, "postgres.cue"), []byte("package ver\n\n#Service: {}\n"), 0o600))
			},
			wantErr: "v16.0.0 is a version dir with no r<N> revision dirs",
		},
		{
			name: "entry outside the package allowlist",
			breakFn: func(t *testing.T, root string) {
				require.NoError(t, os.WriteFile(filepath.Join(root, "packages", "library", "postgres", "notes.txt"), []byte("scratch\n"), 0o600))
			},
			wantErr: "notes.txt is not a version dir, package.cue, or a listed non-CUE file",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := setupVerifyModule(t)
			tc.breakFn(t, dir)

			_, err := runLocalDir(t, dir)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}
