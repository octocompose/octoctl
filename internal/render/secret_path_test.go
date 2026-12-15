package render_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/secrets"
)

func TestBuildKeepsXOctocomposeMetadata(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd := t.TempDir()
	t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: meta-app
services:
  app:
    image: nginx:1.27
    x-octocompose:
      registry-rewrite: false
    secrets: [db_pass]
secrets:
  db_pass:
    file: ./octocompose/secrets/db_pass
    x-octocompose:
      generate: password:32
`)

	secretPlain := []byte("meta-secret-never-printed")
	writeFile(t, filepath.Join(cwd, "octocompose", "secrets", "db_pass.age"), string(encryptSecret(t, secretPlain, id.Recipient())))

	idOpts := &secrets.IdentityOptions{InlineKey: id.String()}
	for _, dryRun := range []bool{true, false} {
		res, err := render.Build(context.Background(), render.Options{
			Cwd:             cwd,
			Target:          "default@incus",
			DryRun:          dryRun,
			IdentityOptions: idOpts,
		})
		require.NoError(t, err, "dryRun=%v: spec validation must accept x-octocompose", dryRun)
		yaml := string(res.YAML)
		require.Contains(t, yaml, "x-octocompose")
		require.Contains(t, yaml, "registry-rewrite: false")
		require.Contains(t, yaml, "generate: password:32")
		require.NotContains(t, yaml, "meta:")
		require.NotContains(t, yaml, "values:")
		require.NotContains(t, yaml, "meta-secret-never-printed")
	}
}

func TestBuildRejectsSecretPathsOutsideDeployment(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	idOpts := &secrets.IdentityOptions{InlineKey: id.String()}

	outside := t.TempDir()
	outsideSecret := filepath.Join(outside, "escape.age")
	require.NoError(t, os.WriteFile(outsideSecret, encryptSecret(t, []byte("escape"), id.Recipient()), 0o600))

	symlinkTarget := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(symlinkTarget, "linked.age"), encryptSecret(t, []byte("linked"), id.Recipient()), 0o600))

	newDeploy := func(t *testing.T, fileValue string) string {
		cwd := t.TempDir()
		t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
		t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: pathsec
services:
  app:
    image: nginx:1.27
    secrets: [tok]
secrets:
  tok:
    file: `+fileValue+`
`)
		return cwd
	}

	buildErr := func(t *testing.T, cwd string) error {
		_, err := render.Build(context.Background(), render.Options{
			Cwd:             cwd,
			Target:          "default@incus",
			IdentityOptions: idOpts,
		})
		return err
	}

	t.Run("absolute path", func(t *testing.T) {
		cwd := newDeploy(t, outsideSecret)
		err := buildErr(t, cwd)
		require.ErrorIs(t, err, render.ErrSecretOutsideDeployment)
		require.Contains(t, err.Error(), "tok")
	})

	t.Run("dotdot escape", func(t *testing.T) {
		cwd := newDeploy(t, "../escape.age")
		require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(cwd), "escape.age"), encryptSecret(t, []byte("escape"), id.Recipient()), 0o600))
		err := buildErr(t, cwd)
		require.ErrorIs(t, err, render.ErrSecretOutsideDeployment)
	})

	t.Run("symlinked directory", func(t *testing.T) {
		cwd := newDeploy(t, "./linked/tok")
		require.NoError(t, os.Symlink(symlinkTarget, filepath.Join(cwd, "linked")))
		err := buildErr(t, cwd)
		require.ErrorIs(t, err, render.ErrSecretOutsideDeployment)
		require.Contains(t, err.Error(), "symlink")
	})

	t.Run("symlinked final component", func(t *testing.T) {
		cwd := newDeploy(t, "./octocompose/secrets/tok")
		require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets"), 0o750))
		require.NoError(t, os.Symlink(filepath.Join(symlinkTarget, "linked.age"), filepath.Join(cwd, "octocompose", "secrets", "tok.age")))
		err := buildErr(t, cwd)
		require.ErrorIs(t, err, render.ErrSecretOutsideDeployment)
		require.Contains(t, err.Error(), "symlink")
	})

	t.Run("builds and git protected", func(t *testing.T) {
		for _, dir := range []string{"builds", ".git"} {
			cwd := newDeploy(t, "./"+dir+"/tok")
			err := buildErr(t, cwd)
			require.ErrorIs(t, err, render.ErrSecretOutsideDeployment, dir)
		}
	})

	t.Run("normal repo-relative secret still renders", func(t *testing.T) {
		cwd := newDeploy(t, "./octocompose/secrets/tok")
		require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "secrets", "tok.age"), encryptSecret(t, []byte("ok-secret"), id.Recipient()), 0o600))
		res, err := render.Build(context.Background(), render.Options{
			Cwd:             cwd,
			Target:          "default@incus",
			IdentityOptions: idOpts,
		})
		require.NoError(t, err)
		got, err := os.ReadFile(filepath.Join(filepath.Dir(res.ComposeFile), "secrets", "tok"))
		require.NoError(t, err)
		require.Equal(t, "ok-secret", string(got))
		require.False(t, strings.Contains(string(res.YAML), "ok-secret"))
	})
}

func TestManagedSecretDefaultsFilePath(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	idOpts := &secrets.IdentityOptions{InlineKey: id.String()}

	root := t.TempDir()
	chartDir := filepath.Join(root, "chart")
	writeFile(t, filepath.Join(chartDir, "cue.mod", "module.cue"), `module: "example.com/sec"
language: version: "v0.18.0"
`)
	writeFile(t, filepath.Join(chartDir, "chart.cue"), `package sec
meta: name: "sec"
secrets: db_password: {
	"x-octocompose": generate: "urlsafe:32"
}
services: web: {
	image: "docker.io/library/nginx:1.27"
	secrets: ["db_password"]
}
`)

	cwd := filepath.Join(root, "deploy")
	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: sec-demo
x-octocompose:
  charts:
    - chart: `+chartDir+`
`)

	// DryRun defaults file: ./octocompose/secrets/db_password without needing the file on disk.
	dryRes, err := render.Build(context.Background(), render.Options{
		Cwd:    cwd,
		Target: "default@incus",
		DryRun: true,
	})
	require.NoError(t, err)
	require.Contains(t, string(dryRes.YAML), "file: ./octocompose/secrets/db_password")

	// Non-DryRun resolves octocompose/secrets/db_password.age and materializes it.
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets"), 0o750))
	require.NoError(t, os.WriteFile(
		filepath.Join(cwd, "octocompose", "secrets", "db_password.age"),
		encryptSecret(t, []byte("super-secret"), id.Recipient()),
		0o600,
	))

	res, err := render.Build(context.Background(), render.Options{
		Cwd:             cwd,
		Target:          "default@incus",
		IdentityOptions: idOpts,
	})
	require.NoError(t, err)
	got, err := os.ReadFile(filepath.Join(filepath.Dir(res.ComposeFile), "secrets", "db_password"))
	require.NoError(t, err)
	require.Equal(t, "super-secret", string(got))
	require.Contains(t, string(res.YAML), "file: ./secrets/db_password")
}
