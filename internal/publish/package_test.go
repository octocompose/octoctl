package publish

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
)

// writeVariantModule creates a module whose package has two version dirs (one
// with variants, one variant key dotted) plus tag and channel bindings.
func writeVariantModule(t *testing.T, root string) string {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Join(root, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "cue.mod", "module.cue"), []byte("module: \"example.com/team/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))

	pkgDir := filepath.Join(root, "packages", "library", "postgres")
	require.NoError(t, os.MkdirAll(filepath.Join(pkgDir, "v15.8.0", "r1"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(pkgDir, "v15.8.0", "r1", "version.cue"), []byte(`package ver

#Service: {
	image:   *"docker.io/library/postgres:15.8" | string
	...
}
`), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(pkgDir, "v16.9.0", "r1"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(pkgDir, "v16.9.0", "r1", "version.cue"), []byte(`package ver

#Service: {
	image:   *"docker.io/library/postgres:16.9" | string
	...
}

variants: {
	"alpine3.24": #Service & {image: "docker.io/library/postgres:16.9-alpine3.24"}
	"ubi":        #Service & {image: "docker.io/library/postgres:16.9-ubi"}
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(pkgDir, "package.cue"), []byte(`package pkg

import (
	v15 "example.com/team/charts/packages/library/postgres/v15.8.0/r1:ver"
	v16 "example.com/team/charts/packages/library/postgres/v16.9.0/r1:ver"
)

tags: {
	"v15":        v15.#Service
	"v16":        v16.#Service
	"latest":     v16.#Service
	"v16-alpine": v16.variants."alpine3.24"
}

channels: {
	alpine: ["alpine3.24", "alpine"]
}
`), 0o600))

	return pkgDir
}

func TestReadLibraryPackage(t *testing.T) {
	pkgDir := writeVariantModule(t, t.TempDir())

	pkg, err := ReadLibraryPackage(pkgDir)
	require.NoError(t, err)

	assert.Equal(t, map[string]LibraryBinding{
		"v15":        {Image: "docker.io/library/postgres:15.8"},
		"v16":        {Image: "docker.io/library/postgres:16.9"},
		"latest":     {Image: "docker.io/library/postgres:16.9"},
		"v16-alpine": {Image: "docker.io/library/postgres:16.9-alpine3.24"},
	}, pkg.Tags)

	assert.Equal(t, map[string]LibraryVersion{
		"v15.8.0": {
			Revision: 1,
			Image:    "docker.io/library/postgres:15.8",
			Variants: map[string]LibraryBinding{},
		},
		"v16.9.0": {
			Revision: 1,
			Image:    "docker.io/library/postgres:16.9",
			Variants: map[string]LibraryBinding{
				"alpine3.24": {Image: "docker.io/library/postgres:16.9-alpine3.24"},
				"ubi":        {Image: "docker.io/library/postgres:16.9-ubi"},
			},
		},
	}, pkg.Versions)

	assert.Equal(t, map[string][]string{"alpine": {"alpine3.24", "alpine"}}, pkg.Channels)
}

func TestChartPackageJSON(t *testing.T) {
	pkgDir := writeVariantModule(t, t.TempDir())

	var out bytes.Buffer
	eng := octo.NewEngine(pkgDir, nil)
	eng.Out = &out
	err := ChartPackage(eng, PackageOptions{Dir: pkgDir, JSON: true})
	require.NoError(t, err)

	var pkg LibraryPackage
	require.NoError(t, json.Unmarshal(out.Bytes(), &pkg))
	assert.Equal(t, "docker.io/library/postgres:16.9-alpine3.24", pkg.Tags["v16-alpine"].Image)
	assert.Equal(t, 1, pkg.Versions["v16.9.0"].Revision)
	assert.Equal(t, "docker.io/library/postgres:16.9", pkg.Versions["v16.9.0"].Image)
	assert.Equal(t, "docker.io/library/postgres:16.9-ubi", pkg.Versions["v16.9.0"].Variants["ubi"].Image)
}
