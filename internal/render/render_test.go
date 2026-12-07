package render_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
	"golang.org/x/crypto/ssh"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/secrets"
	"github.com/octocompose/octoctl/internal/trust"
)

func encryptSecret(t *testing.T, plaintext []byte, recipient age.Recipient) []byte {
	t.Helper()

	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, recipient)
	require.NoError(t, err)
	_, err = w.Write(plaintext)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	return buf.Bytes()
}

func writeFile(t *testing.T, path string, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func TestBuildStandaloneWithOverlaySecretsAndPaths(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	root := t.TempDir()
	cwd := filepath.Join(root, "my-stack")
	require.NoError(t, os.MkdirAll(cwd, 0o750))

	globalCfg := filepath.Join(root, "global.yaml")
	writeFile(t, globalCfg, `
octoctl:
  registries:
    rewrite:
      docker.io: harbor.example.com/dockerhub
`)

	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
x-octocompose:
  octoctl:
    registries:
      rewrite:
        ghcr.io: harbor.example.com/ghcr
services:
  web:
    image: nginx:1.27
    volumes:
      - ./html:/usr/share/nginx/html:ro
      - assets:/opt/assets
      - type: bind
        source: ./conf
        target: /etc/nginx/conf.d
    env_file:
      - ./.env
      - path: ./extra.env
        required: false
    build:
      context: ./docker
    secrets:
      - api_key
  localtool:
    image: ghcr.io/org/tool:v1
    x-octocompose:
      registry-rewrite: false
volumes:
  assets: {}
configs:
  app_cfg:
    file: ./app.toml
secrets:
  api_key:
    file: ./secrets/api_key
    x-octocompose:
      generate: password:32
`)

	writeFile(t, filepath.Join(cwd, "compose.incus.yaml"), `
services:
  web:
    x-incus:
      profiles:
        - default
`)

	secretPlain := []byte("top-secret-api-key")
	secretPath := filepath.Join(cwd, "secrets", "api_key.age")
	require.NoError(t, os.MkdirAll(filepath.Dir(secretPath), 0o750))
	require.NoError(t, os.WriteFile(secretPath, encryptSecret(t, secretPlain, id.Recipient()), 0o600))

	// Create a stale sibling project dir under builds/default@incus/.
	staleDir := filepath.Join(cwd, "builds", "default@incus", "old-project")
	writeFile(t, filepath.Join(staleDir, "compose.yaml"), "name: old-project\n")

	idOpts := &secrets.IdentityOptions{InlineKey: id.String()}

	// DryRun must never decrypt secrets or create new build output.
	dryRes, err := render.Build(context.Background(), render.Options{
		Cwd:              cwd,
		Target:           "default@incus",
		GlobalConfigPath: globalCfg,
		DryRun:           true,
	})
	require.NoError(t, err)
	require.Equal(t, "my-stack", dryRes.Project)
	require.Empty(t, dryRes.ComposeFile)
	require.NotContains(t, string(dryRes.YAML), "top-secret-api-key")
	require.Contains(t, string(dryRes.YAML), "harbor.example.com/dockerhub/library/nginx:1.27")
	require.Contains(t, string(dryRes.YAML), "ghcr.io/org/tool:v1")
	require.NotContains(t, string(dryRes.YAML), "x-octocompose")
	require.DirExists(t, staleDir)

	// Full build materializes secrets, cleans stale dir, and writes builds/default@incus/my-stack/compose.yaml.
	res, err := render.Build(context.Background(), render.Options{
		Cwd:              cwd,
		Target:           "default@incus",
		GlobalConfigPath: globalCfg,
		IdentityOptions:  idOpts,
	})
	require.NoError(t, err)
	require.Equal(t, "my-stack", res.Project)
	wantCompose := filepath.Join(cwd, "builds", "default@incus", "my-stack", "compose.yaml")
	require.Equal(t, wantCompose, res.ComposeFile)
	require.NoDirExists(t, staleDir)

	decPath := filepath.Join(cwd, "builds", "default@incus", "my-stack", "secrets", "api_key")
	decBytes, err := os.ReadFile(decPath)
	require.NoError(t, err)
	require.Equal(t, secretPlain, decBytes)
	info, err := os.Stat(decPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	var rendered struct {
		Name     string `yaml:"name"`
		Services struct {
			Web struct {
				Image   string `yaml:"image"`
				Volumes []any  `yaml:"volumes"`
				EnvFile []any  `yaml:"env_file"`
				Build   struct {
					Context string `yaml:"context"`
				} `yaml:"build"`
				XIncus struct {
					Profiles []string `yaml:"profiles"`
				} `yaml:"x-incus"`
			} `yaml:"web"`
			LocalTool struct {
				Image string `yaml:"image"`
			} `yaml:"localtool"`
		} `yaml:"services"`
		Configs struct {
			AppCfg struct {
				File string `yaml:"file"`
			} `yaml:"app_cfg"`
		} `yaml:"configs"`
		Secrets struct {
			APIKey struct {
				File string `yaml:"file"`
			} `yaml:"api_key"`
		} `yaml:"secrets"`
	}
	onDisk, err := os.ReadFile(wantCompose)
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(onDisk, &rendered))

	require.Equal(t, "my-stack", rendered.Name)
	require.Equal(t, "harbor.example.com/dockerhub/library/nginx:1.27", rendered.Services.Web.Image)
	require.Equal(t, "ghcr.io/org/tool:v1", rendered.Services.LocalTool.Image)
	require.Equal(t, []string{"default"}, rendered.Services.Web.XIncus.Profiles)
	require.Equal(t, filepath.Join(cwd, "docker"), rendered.Services.Web.Build.Context)
	require.Equal(t, filepath.Join(cwd, "app.toml"), rendered.Configs.AppCfg.File)
	require.Equal(t, "./secrets/api_key", rendered.Secrets.APIKey.File)
	require.Equal(t, filepath.Join(cwd, "html")+":/usr/share/nginx/html:ro", rendered.Services.Web.Volumes[0])
	require.Equal(t, "assets:/opt/assets", rendered.Services.Web.Volumes[1])
	require.Equal(t, filepath.Join(cwd, ".env"), rendered.Services.Web.EnvFile[0])
}

func setupLocalChartRepo(t *testing.T, root string) string {
	t.Helper()

	writeFile(t, filepath.Join(root, "cue.mod", "module.cue"), `
module: "github.com/octocompose/charts"
language: {
	version: "v0.18.0"
}
`)
	writeFile(t, filepath.Join(root, "packages", "postgres", "v15.8.0", "r1", "postgres.cue"), `
package postgres

#Service: {
	image:   *"docker.io/library/postgres:15.8" | string
	restart: *"always" | string
	...
}
`)
	writeFile(t, filepath.Join(root, "library", "postgres", "v15", "postgres.cue"), `
package postgres

import pkg "github.com/octocompose/charts/packages/postgres/v15.8.0/r1:postgres"

#Service: pkg.#Service
`)

	appDir := filepath.Join(root, "apps", "penpot", "v2.5.4", "r1")
	writeFile(t, filepath.Join(appDir, "chart.cue"), `
package penpot

meta: {
	name:       "penpot"
	appVersion: "2.5.4"
}
`)
	writeFile(t, filepath.Join(appDir, "config.cue"), `
package penpot

values: {
	public_uri: string & =~"^https?://"
	smtp: {
		host: string
		port: *587 | int & >0 & <=65535
	}
}
`)
	writeFile(t, filepath.Join(appDir, "services.cue"), `
package penpot

import pg "github.com/octocompose/charts/library/postgres/v15:postgres"

secrets: {
	postgres_password: {
		file: *"./secrets/postgres_password" | string
		"x-octocompose": generate: "password:32"
	}
}

services: {
	postgres: pg.#Service & {
		secrets: ["postgres_password"]
	}
	backend: {
		image: *"docker.io/penpotapp/backend:2.5.4" | string
		environment: {
			PENPOT_PUBLIC_URI: values.public_uri
			PENPOT_SMTP_HOST:  values.smtp.host
			PENPOT_SMTP_PORT:  "\(values.smtp.port)"
		}
	}
}
`)
	writeFile(t, filepath.Join(appDir, "services.incus.cue"), `
@if(incus)

package penpot

services: backend: "x-incus": profiles: ["penpot"]
`)

	return appDir
}

func TestBuildLocalChartWithCUEImportsAndEngineTag(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	base := t.TempDir()
	chartRepo := filepath.Join(base, "charts")
	appDir := setupLocalChartRepo(t, chartRepo)

	deployDir := filepath.Join(base, "my-penpot")
	writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: my-penpot
x-octocompose:
  chart: `+appDir+`
  values:
    public_uri: https://penpot.example.com
    smtp:
      host: mail.example.com
services:
  backend:
    image: ghcr.io/custom/penpot-backend:2.5.4
`)

	secretPath := filepath.Join(deployDir, "secrets", "postgres_password.age")
	require.NoError(t, os.MkdirAll(filepath.Dir(secretPath), 0o750))
	require.NoError(t, os.WriteFile(secretPath, encryptSecret(t, []byte("pg-pass"), id.Recipient()), 0o600))

	idOpts := &secrets.IdentityOptions{InlineKey: id.String()}

	// Incus target enables services.incus.cue (@if(incus)).
	incusRes, err := render.Build(context.Background(), render.Options{
		Cwd:             deployDir,
		Target:          "default@incus",
		IdentityOptions: idOpts,
	})
	require.NoError(t, err)
	require.Contains(t, string(incusRes.YAML), "x-incus:")
	require.Contains(t, string(incusRes.YAML), "PENPOT_PUBLIC_URI: https://penpot.example.com")
	require.Contains(t, string(incusRes.YAML), "PENPOT_SMTP_PORT: \"587\"")
	require.Contains(t, string(incusRes.YAML), "ghcr.io/custom/penpot-backend:2.5.4")
	require.NotContains(t, string(incusRes.YAML), "meta:")
	require.NotContains(t, string(incusRes.YAML), "values:")
	require.NotContains(t, string(incusRes.YAML), "pg-pass")

	// Podman target omits @if(incus) file.
	podmanRes, err := render.Build(context.Background(), render.Options{
		Cwd:             deployDir,
		Target:          "default@podman",
		IdentityOptions: idOpts,
	})
	require.NoError(t, err)
	require.NotContains(t, string(podmanRes.YAML), "x-incus:")

	// Missing required chart value fails cleanly and writes no build output.
	badDeploy := filepath.Join(base, "bad-penpot")
	writeFile(t, filepath.Join(badDeploy, "compose.yaml"), `
name: bad-penpot
x-octocompose:
  chart: `+appDir+`
  values:
    smtp:
      host: mail.example.com
`)
	_, err = render.Build(context.Background(), render.Options{
		Cwd:    badDeploy,
		Target: "default@incus",
		DryRun: true,
	})
	require.Error(t, err)
	require.NoDirExists(t, filepath.Join(badDeploy, "builds"))
}

func TestBuildUserComposeCUEWithTags(t *testing.T) {
	cwd := t.TempDir()
	writeFile(t, filepath.Join(cwd, "compose.cue"), `
package stack

name: "fleet-app"
services: app: {
	image: "nginx:1.27"
}
`)
	writeFile(t, filepath.Join(cwd, "compose.prod.cue"), `
@if(prod)

package stack

services: app: restart: "always"
`)
	writeFile(t, filepath.Join(cwd, "compose.incus.cue"), `
@if(incus)

package stack

services: app: "x-incus": profiles: ["prod"]
`)

	res, err := render.Build(context.Background(), render.Options{
		Cwd:    cwd,
		Target: "prod@incus",
		DryRun: true,
	})
	require.NoError(t, err)
	require.Contains(t, string(res.YAML), "restart: always")
	require.Contains(t, string(res.YAML), "x-incus:")

	devRes, err := render.Build(context.Background(), render.Options{
		Cwd:    cwd,
		Target: "dev@podman",
		DryRun: true,
	})
	require.NoError(t, err)
	require.NotContains(t, string(devRes.YAML), "restart: always")
	require.NotContains(t, string(devRes.YAML), "x-incus:")
}

func TestBuildHostPathEdgeCases(t *testing.T) {
	base := t.TempDir()
	cwd := filepath.Join(base, "edge-stack")
	require.NoError(t, os.MkdirAll(cwd, 0o750))

	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: ""
services:
  app:
    image: nginx:1.27
    build: ./app
    env_file: ./.env
    volumes:
      - .:/workspace
      - ../shared:/shared:ro
      - /var/run/docker.sock:/var/run/docker.sock
      - type: bind
        source: data
        target: /data
      - type: volume
        source: named_vol
        target: /named
  remote_build:
    build: https://github.com/example/app.git
    env_file:
      - /etc/already-abs.env
volumes:
  named_vol: {}
configs:
  abs_cfg:
    file: /etc/app/config.toml
`)

	res, err := render.Build(context.Background(), render.Options{
		Cwd:    cwd,
		Target: "default@docker",
		DryRun: true,
	})
	require.NoError(t, err)
	require.Equal(t, "edge-stack", res.Project)

	var rendered struct {
		Name     string `yaml:"name"`
		Services struct {
			App struct {
				Build   string `yaml:"build"`
				EnvFile string `yaml:"env_file"`
				Volumes []any  `yaml:"volumes"`
			} `yaml:"app"`
			RemoteBuild struct {
				Build   string   `yaml:"build"`
				EnvFile []string `yaml:"env_file"`
			} `yaml:"remote_build"`
		} `yaml:"services"`
		Configs struct {
			AbsCfg struct {
				File string `yaml:"file"`
			} `yaml:"abs_cfg"`
		} `yaml:"configs"`
	}
	require.NoError(t, yaml.Unmarshal(res.YAML, &rendered))

	require.Equal(t, "edge-stack", rendered.Name)
	require.Equal(t, filepath.Join(cwd, "app"), rendered.Services.App.Build)
	require.Equal(t, filepath.Join(cwd, ".env"), rendered.Services.App.EnvFile)
	require.Equal(t, cwd+":/workspace", rendered.Services.App.Volumes[0])
	require.Equal(t, filepath.Join(base, "shared")+":/shared:ro", rendered.Services.App.Volumes[1])
	require.Equal(t, "/var/run/docker.sock:/var/run/docker.sock", rendered.Services.App.Volumes[2])
	bindVol, ok := rendered.Services.App.Volumes[3].(map[string]any)
	require.True(t, ok)
	require.Equal(t, filepath.Join(cwd, "data"), bindVol["source"])
	namedVol, ok := rendered.Services.App.Volumes[4].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "named_vol", namedVol["source"])
	require.Equal(t, "https://github.com/example/app.git", rendered.Services.RemoteBuild.Build)
	require.Equal(t, []string{"/etc/already-abs.env"}, rendered.Services.RemoteBuild.EnvFile)
	require.Equal(t, "/etc/app/config.toml", rendered.Configs.AbsCfg.File)
}

func TestBuildSecretsLifecycle(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd := t.TempDir()
	keyPath := filepath.Join(t.TempDir(), "age.key")
	writeFile(t, keyPath, id.String()+"\n")

	// Isolate host env so identity comes strictly from x-octocompose.octoctl.age.identities.
	t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: sec-app
x-octocompose:
  octoctl:
    age:
      identities:
        - `+keyPath+`
services:
  app:
    image: nginx:1.27
    secrets: [db_pass, plain_tok]
secrets:
  db_pass:
    file: ./secrets/db_pass
  plain_tok:
    file: ./secrets/plain_tok
`)

	rootAge := filepath.Join(cwd, "secrets", "db_pass.age")
	prodAge := filepath.Join(cwd, "octocompose", "targets", "prod@incus", "secrets", "db_pass.age")
	require.NoError(t, os.MkdirAll(filepath.Dir(rootAge), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Dir(prodAge), 0o750))
	require.NoError(t, os.WriteFile(rootAge, encryptSecret(t, []byte("root-secret"), id.Recipient()), 0o600))
	require.NoError(t, os.WriteFile(prodAge, encryptSecret(t, []byte("prod-secret"), id.Recipient()), 0o600))
	writeFile(t, filepath.Join(cwd, "secrets", "plain_tok"), "plain-token-value")

	// prod@incus picks target-specific secret and loads age identity from compose.yaml config.
	prodRes, err := render.Build(context.Background(), render.Options{
		Cwd:    cwd,
		Target: "prod@incus",
	})
	require.NoError(t, err)
	prodDir := filepath.Dir(prodRes.ComposeFile)

	gotDB, err := os.ReadFile(filepath.Join(prodDir, "secrets", "db_pass"))
	require.NoError(t, err)
	require.Equal(t, []byte("prod-secret"), gotDB)

	gotPlain, err := os.ReadFile(filepath.Join(prodDir, "secrets", "plain_tok"))
	require.NoError(t, err)
	require.Equal(t, []byte("plain-token-value"), gotPlain)

	// Removing secrets on a subsequent render removes stale decrypted files from builds/.
	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: sec-app
services:
  app:
    image: nginx:1.27
`)
	_, err = render.Build(context.Background(), render.Options{
		Cwd:    cwd,
		Target: "prod@incus",
	})
	require.NoError(t, err)
	require.NoDirExists(t, filepath.Join(prodDir, "secrets"))

	// Encrypted secret with zero identities returns ErrNoIdentities.
	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: sec-app
services:
  app:
    image: nginx:1.27
    secrets: [db_pass]
secrets:
  db_pass:
    file: ./secrets/db_pass
`)
	_, err = render.Build(context.Background(), render.Options{
		Cwd:             cwd,
		Target:          "prod@incus",
		IdentityOptions: &secrets.IdentityOptions{},
	})
	require.ErrorIs(t, err, secrets.ErrNoIdentities)
}

func TestBuildRelativeChartInvariantAndNegatedTag(t *testing.T) {
	base := t.TempDir()
	chartRepo := filepath.Join(base, "charts")
	setupLocalChartRepo(t, chartRepo)

	// Add a chart file with a locked non-default invariant and a negated @if(!incus) file.
	appDir := filepath.Join(chartRepo, "apps", "penpot", "v2.5.4", "r1")
	writeFile(t, filepath.Join(appDir, "locked.cue"), `
package penpot

services: backend: stop_grace_period: "30s"
`)
	writeFile(t, filepath.Join(appDir, "services.non_incus.cue"), `
@if(!incus)

package penpot

services: backend: labels: engine_group: "standard"
`)

	deployDir := filepath.Join(base, "deploy")
	writeFile(t, filepath.Join(deployDir, "compose.cue"), `
package deploy

name: "rel-penpot"
"x-octocompose": {
	chart: "../charts/apps/penpot/v2.5.4/r1"
	values: {
		public_uri: "https://penpot.example.com"
		smtp: host: "mail.example.com"
	}
}
`)

	podmanRes, err := render.Build(context.Background(), render.Options{
		Cwd:    deployDir,
		Target: "default@podman",
		DryRun: true,
	})
	require.NoError(t, err)
	require.Contains(t, string(podmanRes.YAML), "engine_group: standard")
	require.NotContains(t, string(podmanRes.YAML), "x-incus:")

	incusRes, err := render.Build(context.Background(), render.Options{
		Cwd:    deployDir,
		Target: "default@incus",
		DryRun: true,
	})
	require.NoError(t, err)
	require.NotContains(t, string(incusRes.YAML), "engine_group:")
	require.Contains(t, string(incusRes.YAML), "x-incus:")

	// Overriding a chart's locked non-default field fails CUE unification.
	conflictDir := filepath.Join(base, "conflict")
	writeFile(t, filepath.Join(conflictDir, "compose.yaml"), `
name: conflict
x-octocompose:
  chart: ../charts/apps/penpot/v2.5.4/r1
  values:
    public_uri: https://penpot.example.com
    smtp:
      host: mail.example.com
services:
  backend:
    stop_grace_period: 5s
`)
	_, err = render.Build(context.Background(), render.Options{
		Cwd:    conflictDir,
		Target: "default@incus",
		DryRun: true,
	})
	require.Error(t, err)
}

func TestBuildErrorPaths(t *testing.T) {
	t.Run("canceled context aborts immediately", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := render.Build(ctx, render.Options{
			Cwd:    t.TempDir(),
			Target: "default@incus",
		})
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("empty cwd fails", func(t *testing.T) {
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    "",
			Target: "default@incus",
		})
		require.Error(t, err)
	})

	t.Run("invalid target formats", func(t *testing.T) {
		for _, target := range []string{"", "default", "@incus", "default@"} {
			_, err := render.Build(context.Background(), render.Options{
				Cwd:    t.TempDir(),
				Target: target,
			})
			require.ErrorIs(t, err, render.ErrInvalidTarget, "target=%q", target)
		}
	})

	t.Run("corrupt global config fails", func(t *testing.T) {
		badGlobal := filepath.Join(t.TempDir(), "bad.yaml")
		writeFile(t, badGlobal, "octoctl: [invalid")
		_, err := render.Build(context.Background(), render.Options{
			Cwd:              t.TempDir(),
			Target:           "default@incus",
			GlobalConfigPath: badGlobal,
		})
		require.Error(t, err)
	})

	t.Run("missing compose file", func(t *testing.T) {
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    t.TempDir(),
			Target: "default@incus",
		})
		require.ErrorIs(t, err, config.ErrNotFound)
	})

	t.Run("invalid compose.yaml syntax", func(t *testing.T) {
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.yaml"), "services: [unclosed")
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@incus",
			DryRun: true,
		})
		require.Error(t, err)
	})

	t.Run("invalid operator overlay syntax", func(t *testing.T) {
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.yaml"), "services:\n  app:\n    image: nginx\n")
		writeFile(t, filepath.Join(cwd, "compose.incus.yaml"), "services: [unclosed")
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@incus",
			DryRun: true,
		})
		require.Error(t, err)
	})

	t.Run("invalid compose.cue syntax", func(t *testing.T) {
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.cue"), "package bad\nservices: {\n")
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@incus",
			DryRun: true,
		})
		require.Error(t, err)
	})

	t.Run("invalid x-octocompose top-level block", func(t *testing.T) {
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
x-octocompose:
  octoctl:
    operator: kubernetes
services:
  app:
    image: nginx
`)
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@incus",
			DryRun: true,
		})
		require.Error(t, err)
	})

	t.Run("rejects misspelled unknown keys inside x-octocompose and x-octocompose.octoctl", func(t *testing.T) {
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
x-octocompose:
  octoctl2:
    operator: incus
services:
  app:
    image: nginx
`)
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@incus",
			DryRun: true,
		})
		require.Error(t, err)

		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
x-octocompose:
  octoctl:
    operator2: incus
services:
  app:
    image: nginx
`)
		_, err = render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@incus",
			DryRun: true,
		})
		require.Error(t, err)
	})

	t.Run("missing local chart path fails", func(t *testing.T) {
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
x-octocompose:
  chart: ./does-not-exist
`)
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@incus",
			DryRun: true,
		})
		require.Error(t, err)
	})

	t.Run("remote chart ref without checkout", func(t *testing.T) {
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
x-octocompose:
  chart: github.com/octocompose/charts/apps/penpot
`)
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@incus",
			DryRun: true,
		})
		require.ErrorIs(t, err, render.ErrRemoteChart)
	})

	t.Run("missing secret file aborts before writing build output", func(t *testing.T) {
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
services:
  app:
    image: nginx
    secrets: [pw]
secrets:
  pw:
    file: ./secrets/missing_pw
`)
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@incus",
		})
		require.ErrorIs(t, err, secrets.ErrNotFound)
		require.NoDirExists(t, filepath.Join(cwd, "builds"))
	})

	t.Run("ambiguous secret aborts before writing build output", func(t *testing.T) {
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
services:
  app:
    image: nginx
    secrets: [pw]
secrets:
  pw:
    file: ./secrets/pw
`)
		writeFile(t, filepath.Join(cwd, "secrets", "pw"), "plain")
		writeFile(t, filepath.Join(cwd, "secrets", "pw.age"), "enc")

		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@incus",
		})
		require.ErrorIs(t, err, secrets.ErrAmbiguousSecret)
		require.NoDirExists(t, filepath.Join(cwd, "builds"))
	})
}

func TestBuildPinnedSignedRemoteChartViaMirror(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))

	pemBlock, err := ssh.MarshalPrivateKey(priv, "")
	require.NoError(t, err)
	keyPath := filepath.Join(t.TempDir(), "signing_key")
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(pemBlock), 0o600))

	// Create a real local Git chart repo mirror with an SSH-signed commit.
	mirrorDir := t.TempDir()
	setupLocalChartRepo(t, mirrorDir)
	require.NoError(t, trust.WriteSigner(filepath.Join(mirrorDir, "signers"), "jochumdev/key1.pub", pubLine))

	runGit := func(args ...string) string {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = mirrorDir
		out, gErr := cmd.CombinedOutput()
		require.NoError(t, gErr, "git %v: %s", args, string(out))
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Maintainer")
	runGit("config", "user.email", "maint@example.com")
	runGit("add", "-A")
	runGit("-c", "gpg.format=ssh", "-c", "user.signingkey="+keyPath, "-c", "commit.gpgsign=true", "commit", "-S", "-m", "release penpot v2.5.4/r1")
	rev := runGit("rev-parse", "HEAD")

	// Set up deployment pinned to the signed commit with repos.rewrite pointing to the local mirror.
	deployDir := t.TempDir()
	writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: pinned-penpot
x-octocompose:
  chart: github.com/octocompose/charts/apps/penpot
  octoctl:
    repos:
      rewrite:
        github.com/octocompose/charts: `+mirrorDir+`
  values:
    public_uri: https://penpot.example.com
    smtp:
      host: mail.example.com
`)
	require.NoError(t, git.WriteSourcePin(deployDir, "github.com/octocompose/charts", git.SourcePin{
		URL:      "https://github.com/octocompose/charts.git",
		Branch:   "main",
		Revision: rev,
	}))
	require.NoError(t, git.WriteTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/penpot", git.Version{
		Semver:   "v2.5.4",
		Revision: 1,
	}))

	cacheDir := t.TempDir()

	// Without trusted signers pinned, render MUST refuse to evaluate the chart.
	_, err = render.Build(context.Background(), render.Options{
		Cwd:      deployDir,
		Target:   "default@incus",
		CacheDir: cacheDir,
		DryRun:   true,
	})
	require.ErrorIs(t, err, trust.ErrNoSigners)

	// Pin the signer key under octocompose/signers/<repo>/ -> render succeeds!
	require.NoError(t, trust.WriteSigner(trust.SignersDir(deployDir, "github.com/octocompose/charts"), "jochumdev/key1.pub", pubLine))

	res, err := render.Build(context.Background(), render.Options{
		Cwd:      deployDir,
		Target:   "default@incus",
		CacheDir: cacheDir,
		DryRun:   true,
	})
	require.NoError(t, err)
	require.Equal(t, "pinned-penpot", res.Project)
	require.Contains(t, string(res.YAML), "PENPOT_PUBLIC_URI: https://penpot.example.com")
	require.Contains(t, string(res.YAML), "x-incus:")
}
