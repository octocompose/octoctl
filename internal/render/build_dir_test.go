package render_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/secrets"
)

func snapshotDir(t *testing.T, dir string) map[string]string {
	t.Helper()

	out := make(map[string]string)
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[rel] = "<dir>"
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[rel] = string(data)

		return nil
	})
	require.NoError(t, err)

	return out
}

// secretDeployment writes a deployment whose render materializes one secret.
func secretDeployment(t *testing.T) (string, *secrets.IdentityOptions) {
	t.Helper()

	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd := t.TempDir()
	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: staged
services:
  web:
    image: nginx:1.27
    secrets:
      - api_key
secrets:
  api_key:
    file: ./octocompose/secrets/api_key
`)
	secretPath := filepath.Join(cwd, "octocompose", "secrets", "api_key.age")
	require.NoError(t, os.MkdirAll(filepath.Dir(secretPath), 0o750))
	require.NoError(t, os.WriteFile(secretPath, encryptSecret(t, []byte("staged-secret"), id.Recipient()), 0o600))

	return cwd, &secrets.IdentityOptions{InlineKey: id.String()}
}

func TestBuildDirWritesStagedBuildAndLeavesTheLiveBuildAlone(t *testing.T) {
	cwd, idOpts := secretDeployment(t)
	opts := render.Options{
		Cwd:             cwd,
		Target:          "default@incus",
		IdentityOptions: idOpts,
	}

	_, err := render.Build(context.Background(), opts)
	require.NoError(t, err)
	live := filepath.Join(cwd, "builds", "default@incus")
	before := snapshotDir(t, live)

	opts.BuildDir = filepath.Join(cwd, "builds", "default@incus.new")
	require.NoError(t, os.MkdirAll(opts.BuildDir, 0o750))
	staged, err := render.Build(context.Background(), opts)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(cwd, "builds", "default@incus.new", "staged", "compose.yaml"), staged.ComposeFile)

	secretBytes, err := os.ReadFile(filepath.Join(cwd, "builds", "default@incus.new", "staged", "secrets", "api_key"))
	require.NoError(t, err)
	require.Equal(t, "staged-secret", string(secretBytes))

	require.Equal(t, before, snapshotDir(t, live))
}

func TestLiveBuildRepairsTransientsAndAStagedBuildLeavesThemAlone(t *testing.T) {
	cwd, idOpts := secretDeployment(t)
	opts := render.Options{
		Cwd:             cwd,
		Target:          "default@incus",
		IdentityOptions: idOpts,
	}

	_, err := render.Build(context.Background(), opts)
	require.NoError(t, err)

	builds := filepath.Join(cwd, "builds")
	require.NoError(t, os.MkdirAll(filepath.Join(builds, "default@incus.old", "stale"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(builds, "default@incus.new", "stale"), 0o750))

	_, err = render.Build(context.Background(), opts)
	require.NoError(t, err)
	require.NoDirExists(t, filepath.Join(builds, "default@incus.new"))
	require.NoDirExists(t, filepath.Join(builds, "default@incus.old"))

	require.NoError(t, os.MkdirAll(filepath.Join(builds, "default@incus.old", "stale"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(builds, "default@incus.new", "stale"), 0o750))
	opts.BuildDir = filepath.Join(builds, "stage")
	require.NoError(t, os.MkdirAll(opts.BuildDir, 0o750))
	_, err = render.Build(context.Background(), opts)
	require.NoError(t, err)
	require.DirExists(t, filepath.Join(builds, "default@incus.old", "stale"))
	require.DirExists(t, filepath.Join(builds, "default@incus.new", "stale"))
	require.DirExists(t, filepath.Join(builds, "default@incus"))
}
