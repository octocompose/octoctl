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

// featureDeployment writes a deployment with one active feature shipped by
// its local chart repo.
func featureDeployment(t *testing.T) string {
	t.Helper()

	cwd := t.TempDir()
	repo := filepath.Join(cwd, "charts")
	chartDir := filepath.Join(repo, "apps", "demo", "v1.0.0", "r1")
	write := func(path string, body string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	write(filepath.Join(repo, "cue.mod", "module.cue"), "module: \"example.com/charts\"\nlanguage: version: \"v0.18.0\"\n")
	write(filepath.Join(chartDir, "chart.cue"), "package demo\n\nmeta: name: \"demo\"\n")
	write(filepath.Join(chartDir, "services.cue"), "package demo\n\nservices: web: image: \"nginx:1.27\"\n")
	write(filepath.Join(repo, "features", "demo-net", "r1", "feature.cue"), `package feature

#Feature: {
	#Values: {
		services: [string]: {ipv4: *"" | string}
	}
	#Service: {
		s: {ipv4: *"" | string}
		out: {
			if s.ipv4 != "" {
				networks: {default: {"ipv4_address": s.ipv4}}
			}
		}
	}
}
`)
	write(filepath.Join(cwd, "compose.yaml"), "name: staged\n\nx-octocompose:\n  octoctl:\n    features:\n      demo-net:\n        incus:\n          local:\n            values:\n              services:\n                web:\n                  ipv4: 10.0.0.53\n  charts:\n    - chart: "+chartDir+"\n")

	return cwd
}

func TestStagedRenderWritesOverlaysBesideCompose(t *testing.T) {
	cwd := featureDeployment(t)
	opts := render.Options{
		Cwd:             cwd,
		Target:          "default@incus",
		ContextResolver: func(context.Context, string) (string, error) { return "local", nil },
	}

	staging := filepath.Join(cwd, "builds", "default@incus.new")
	require.NoError(t, os.MkdirAll(staging, 0o750))
	opts.BuildDir = staging
	res, err := render.Build(context.Background(), opts)
	require.NoError(t, err)

	require.Equal(t, filepath.Join(staging, "staged", "compose.yaml"), res.ComposeFile)
	require.Equal(t, []string{filepath.Join(staging, "staged", "compose.demo-net.yaml")}, res.Overlays)

	overlay, err := os.ReadFile(res.Overlays[0])
	require.NoError(t, err)
	require.Contains(t, string(overlay), "ipv4_address: 10.0.0.53")

	// The merged view (config show) carries the overlay's attachment.
	require.Contains(t, string(res.YAML), "ipv4_address: 10.0.0.53")

	// The staged overlay is what the live build lacks: nothing outside the
	// staging dir was written.
	require.NoDirExists(t, filepath.Join(cwd, "builds", "default@incus"))
}
