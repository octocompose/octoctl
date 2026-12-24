package render_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/octocompose/octoctl/internal/shared"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"filippo.io/age"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
	"golang.org/x/crypto/ssh"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/secrets"
	"github.com/octocompose/octoctl/internal/testutil"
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
    file: ./octocompose/secrets/api_key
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
	secretPath := filepath.Join(cwd, "octocompose", "secrets", "api_key.age")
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
	// x-octocompose metadata stays inspectable at service and secret level;
	// authoring keys meta/values are still stripped.
	require.Contains(t, string(dryRes.YAML), "x-octocompose")
	require.Contains(t, string(dryRes.YAML), "registry-rewrite: false")
	require.Contains(t, string(dryRes.YAML), "generate: password:32")
	require.NotContains(t, string(dryRes.YAML), "meta:")
	require.NotContains(t, string(dryRes.YAML), "values:")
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
	writeFile(t, filepath.Join(root, "packages", "library", "postgres", "v15.8.0", "r1", "version.cue"), `
package ver

#Service: {
	image:   *"docker.io/library/postgres:15.8" | string
	restart: *"always" | string
	...
}
`)
	// "alpine3.24" keeps the dotted quoted-key parse trap covered: a variant
	// key carrying the base image version is not a valid bare label.
	writeFile(t, filepath.Join(root, "packages", "library", "postgres", "v16.9.0", "r1", "version.cue"), `
package ver

#Service: {
	image:   *"docker.io/library/postgres:16.9" | string
	restart: *"always" | string
	...
}

variants: {
	"alpine3.24": #Service & {image: "docker.io/library/postgres:16.9-alpine3.24"}
	"ubi":        #Service & {image: "docker.io/library/postgres:16.9-ubi"}
}
`)
	writeFile(t, filepath.Join(root, "packages", "library", "postgres", "package.cue"), `
package pkg

import (
	v15 "github.com/octocompose/charts/packages/library/postgres/v15.8.0/r1:ver"
	v16 "github.com/octocompose/charts/packages/library/postgres/v16.9.0/r1:ver"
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

import pg "github.com/octocompose/charts/packages/library/postgres:pkg"

secrets: {
	postgres_password: {
		file: *"./octocompose/secrets/postgres_password" | string
		"x-octocompose": generate: "password:32"
	}
}

services: {
	postgres: pg.tags."v15" & {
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

	// An app on a variant tag, and one importing a variant straight from the
	// version dir (the escape hatch with no manifest in between).
	variantDir := filepath.Join(root, "apps", "variantapp", "v1.0.0", "r1")
	writeFile(t, filepath.Join(variantDir, "chart.cue"), `
package variantapp

meta: {
	name:       "variantapp"
	appVersion: "1.0.0"
}
`)
	writeFile(t, filepath.Join(variantDir, "services.cue"), `
package variantapp

import pg "github.com/octocompose/charts/packages/library/postgres:pkg"

services: {
	db: pg.tags."v16-alpine" & {
		restart: "always"
	}
}
`)

	directDir := filepath.Join(root, "apps", "directapp", "v1.0.0", "r1")
	writeFile(t, filepath.Join(directDir, "chart.cue"), `
package directapp

meta: {
	name:       "directapp"
	appVersion: "1.0.0"
}
`)
	writeFile(t, filepath.Join(directDir, "services.cue"), `
package directapp

import pg16 "github.com/octocompose/charts/packages/library/postgres/v16.9.0/r1:ver"

services: {
	db: pg16.variants."alpine3.24" & {
		restart: "always"
	}
}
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
  charts:
    - chart: `+appDir+`
      values:
        public_uri: https://penpot.example.com
        smtp:
          host: mail.example.com
services:
  backend:
    image: ghcr.io/custom/penpot-backend:2.5.4
`)

	secretPath := filepath.Join(deployDir, "octocompose", "secrets", "postgres_password.age")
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
  charts:
    - chart: `+appDir+`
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

// The three ways an app consumes a library package: a base tag, a variant tag,
// and a variant imported straight from the version dir.
func TestBuildLibraryPackageTagsAndVariants(t *testing.T) {
	base := t.TempDir()
	chartRepo := filepath.Join(base, "charts")
	appDir := setupLocalChartRepo(t, chartRepo)

	cases := []struct {
		name      string
		appDir    string
		values    string
		wantImage string
	}{
		{
			name:      "base tag",
			appDir:    appDir,
			values:    "        public_uri: https://penpot.example.com\n        smtp:\n          host: mail.example.com\n",
			wantImage: "docker.io/library/postgres:15.8",
		},
		{
			name:      "variant tag",
			appDir:    filepath.Join(chartRepo, "apps", "variantapp", "v1.0.0", "r1"),
			wantImage: "docker.io/library/postgres:16.9-alpine3.24",
		},
		{
			name:      "direct version import",
			appDir:    filepath.Join(chartRepo, "apps", "directapp", "v1.0.0", "r1"),
			wantImage: "docker.io/library/postgres:16.9-alpine3.24",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deployDir := filepath.Join(base, "deploy")
			compose := "name: lib-test\nx-octocompose:\n  charts:\n    - chart: " + tc.appDir + "\n"
			if tc.values != "" {
				compose += "      values:\n" + tc.values
			}
			writeFile(t, filepath.Join(deployDir, "compose.yaml"), compose)

			res, err := render.Build(context.Background(), render.Options{
				Cwd:    deployDir,
				Target: "default@incus",
				DryRun: true,
			})
			require.NoError(t, err)
			require.Contains(t, string(res.YAML), "image: "+tc.wantImage)
		})
	}
}

func TestBuildMultipleCharts(t *testing.T) {
	base := t.TempDir()

	makeChart := func(name string, port int) string {
		dir := filepath.Join(base, "charts", name, "v1.0.0", "r1")
		writeFile(t, filepath.Join(base, "charts", "cue.mod", "module.cue"), `
module: "example.com/charts"
language: {
	version: "v0.18.0"
}
`)
		writeFile(t, filepath.Join(dir, "chart.cue"), `
package `+name+`

meta: {
	name:       "`+name+`"
	appVersion: "1.0.0"
}
`)
		writeFile(t, filepath.Join(dir, "config.cue"), `
package `+name+`

values: {
	port: *`+strconv.Itoa(port)+` | int & >0 & <=65535
}
`)
		writeFile(t, filepath.Join(dir, "services.cue"), `
package `+name+`

services: `+name+`: {
	image: "docker.io/library/nginx:1.27"
	environment: PORT: "\(values.port)"
}
`)
		return dir
	}
	alphaDir := makeChart("alpha", 8001)
	betaDir := makeChart("beta", 9001)

	deployDir := filepath.Join(base, "multi")
	writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: multi
x-octocompose:
  charts:
    - chart: `+alphaDir+`
      values:
        port: 8080
    - chart: `+betaDir+`
services:
  proxy:
    image: docker.io/library/nginx:1.27
    ports:
      - "80:80"
`)

	res, err := render.Build(context.Background(), render.Options{
		Cwd:    deployDir,
		Target: "default@incus",
		DryRun: true,
	})
	require.NoError(t, err)

	// Both chart fragments and the user service unify at the top level.
	require.Contains(t, string(res.YAML), "alpha:")
	require.Contains(t, string(res.YAML), "beta:")
	require.Contains(t, string(res.YAML), "proxy:")
	// Per-instance values stay isolated: alpha is overridden, beta keeps its default.
	require.Contains(t, string(res.YAML), "PORT: \"8080\"")
	require.Contains(t, string(res.YAML), "PORT: \"9001\"")
	require.NotContains(t, string(res.YAML), "meta:")
	require.NotContains(t, string(res.YAML), "values:")

	require.Len(t, res.Charts, 2)
	require.Equal(t, alphaDir, res.Charts[0].Dir)
	require.Equal(t, betaDir, res.Charts[1].Dir)
	require.True(t, res.Charts[0].Local)
	require.True(t, res.Charts[1].Local)

	// Two instances of one prefixed chart coexist with different prefix/port.
	prefixDir := filepath.Join(base, "charts", "pref", "v1.0.0", "r1")
	writeFile(t, filepath.Join(prefixDir, "chart.cue"), `
package pref

meta: {
	name:       "pref"
	appVersion: "1.0.0"
}
`)
	writeFile(t, filepath.Join(prefixDir, "config.cue"), `
package pref

values: {
	prefix: *"pref_" | string
	port:   *8000 | int & >0 & <=65535
}
`)
	writeFile(t, filepath.Join(prefixDir, "services.cue"), `
package pref

services: "\(values.prefix)web": {
	image: "docker.io/library/nginx:1.27"
	environment: PORT: "\(values.port)"
}
`)

	twinDir := filepath.Join(base, "twin")
	writeFile(t, filepath.Join(twinDir, "compose.yaml"), `
name: twin
x-octocompose:
  charts:
    - chart: `+prefixDir+`
      values:
        prefix: "a_"
        port: 8001
    - chart: `+prefixDir+`
      values:
        prefix: "b_"
        port: 8002
`)
	twinRes, err := render.Build(context.Background(), render.Options{
		Cwd:    twinDir,
		Target: "default@incus",
		DryRun: true,
	})
	require.NoError(t, err)
	require.Contains(t, string(twinRes.YAML), "a_web:")
	require.Contains(t, string(twinRes.YAML), "b_web:")
	require.Contains(t, string(twinRes.YAML), "PORT: \"8001\"")
	require.Contains(t, string(twinRes.YAML), "PORT: \"8002\"")
	require.Len(t, twinRes.Charts, 2)
}

func TestBuildMultiChartErrors(t *testing.T) {
	base := t.TempDir()

	writeChart := func(name string) string {
		dir := filepath.Join(base, "charts", name, "v1.0.0", "r1")
		writeFile(t, filepath.Join(base, "charts", "cue.mod", "module.cue"), `
module: "example.com/charts"
language: {
	version: "v0.18.0"
}
`)
		writeFile(t, filepath.Join(dir, "chart.cue"), `
package `+name+`

meta: {
	name:       "`+name+`"
	appVersion: "1.0.0"
}
`)
		writeFile(t, filepath.Join(dir, "services.cue"), `
package `+name+`

services: `+name+`: image: "docker.io/library/nginx:1.27"
`)
		return dir
	}
	alphaDir := writeChart("alpha")

	build := func(t *testing.T, compose string) error {
		t.Helper()
		deployDir := filepath.Join(base, "deploy-"+nameHash(compose))
		writeFile(t, filepath.Join(deployDir, "compose.yaml"), compose)
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    deployDir,
			Target: "default@incus",
			DryRun: true,
		})
		return err
	}

	t.Run("same chart twice collides on service name and names both refs", func(t *testing.T) {
		err := build(t, `
name: dup
x-octocompose:
  charts:
    - chart: `+alphaDir+`
    - chart: `+alphaDir+`
`)
		require.Error(t, err)
		require.Contains(t, err.Error(), `charts[0] (`+alphaDir+`) and charts[1] (`+alphaDir+`) both define service "alpha"`)
	})

	t.Run("legacy chart key gets the migration message", func(t *testing.T) {
		err := build(t, `
name: legacy
x-octocompose:
  chart: `+alphaDir+`
`)
		require.Error(t, err)
		require.Contains(t, err.Error(), "x-octocompose.chart was replaced by x-octocompose.charts")
	})

	t.Run("legacy values key gets the migration message", func(t *testing.T) {
		err := build(t, `
name: legacy-values
x-octocompose:
  charts:
    - chart: `+alphaDir+`
  values:
    port: 8080
`)
		require.Error(t, err)
		require.Contains(t, err.Error(), "x-octocompose.values was replaced by per-chart values")
	})

	t.Run("chart defining x-octocompose.charts is rejected", func(t *testing.T) {
		nestedDir := filepath.Join(base, "charts", "nested", "v1.0.0", "r1")
		writeFile(t, filepath.Join(nestedDir, "chart.cue"), `
package nested

meta: name: "nested"
"x-octocompose": charts: [{chart: "`+alphaDir+`"}]
services: nested: image: "docker.io/library/nginx:1.27"
`)
		err := build(t, `
name: nested
x-octocompose:
  charts:
    - chart: `+nestedDir+`
`)
		require.Error(t, err)
		require.Contains(t, err.Error(), "a chart is not a stack")
	})
}

func nameHash(s string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return strconv.FormatUint(uint64(h.Sum32()), 16)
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
    file: ./octocompose/secrets/db_pass
  plain_tok:
    file: ./octocompose/secrets/plain_tok
`)

	rootAge := filepath.Join(cwd, "octocompose", "secrets", "db_pass.age")
	prodAge := filepath.Join(cwd, "octocompose", "targets", "prod@incus", "secrets", "db_pass.age")
	require.NoError(t, os.MkdirAll(filepath.Dir(rootAge), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Dir(prodAge), 0o750))
	require.NoError(t, os.WriteFile(rootAge, encryptSecret(t, []byte("root-secret"), id.Recipient()), 0o600))
	require.NoError(t, os.WriteFile(prodAge, encryptSecret(t, []byte("prod-secret"), id.Recipient()), 0o600))
	writeFile(t, filepath.Join(cwd, "octocompose", "secrets", "plain_tok"), "plain-token-value")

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
    file: ./octocompose/secrets/db_pass
`)
	_, err = render.Build(context.Background(), render.Options{
		Cwd:             cwd,
		Target:          "prod@incus",
		IdentityOptions: &secrets.IdentityOptions{},
	})
	require.ErrorIs(t, err, secrets.ErrNoIdentities)
}

func TestBuildEnvironmentSecrets(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd := t.TempDir()
	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: envsec
services:
  app:
    image: nginx:1.27
    environment:
      DB_PASSWORD: "${DB_PASSWORD}"
    secrets: [db_password]
secrets:
  db_password:
    environment: "DB_PASSWORD"
    x-octocompose:
      generate: "urlsafe:32"
  shell_provided:
    environment: "SHELL_PROVIDED"
  ext_secret:
    environment: "EXT_SECRET"
    external: true
`)

	secretPath := filepath.Join(cwd, "octocompose", "secrets", "db_password.age")
	require.NoError(t, os.MkdirAll(filepath.Dir(secretPath), 0o750))
	require.NoError(t, os.WriteFile(secretPath, encryptSecret(t, []byte("s3cr3t-value"), id.Recipient()), 0o600))

	idOpts := &secrets.IdentityOptions{InlineKey: id.String()}

	// Dry-run decrypts nothing.
	dryRes, err := render.Build(context.Background(), render.Options{
		Cwd:             cwd,
		Target:          "default@incus",
		DryRun:          true,
		IdentityOptions: idOpts,
	})
	require.NoError(t, err)
	require.Empty(t, dryRes.EnvSecrets)

	res, err := render.Build(context.Background(), render.Options{
		Cwd:             cwd,
		Target:          "default@incus",
		IdentityOptions: idOpts,
	})
	require.NoError(t, err)

	// Only the managed environment: secret is decrypted; unmanaged and
	// external ones stay untouched.
	require.Equal(t, map[string]string{"DB_PASSWORD": "s3cr3t-value"}, res.EnvSecrets)

	// ${DB_PASSWORD} stays in the YAML for operator-side interpolation and
	// the plaintext appears neither in memory output nor on disk.
	require.Contains(t, string(res.YAML), "${DB_PASSWORD}")
	require.NotContains(t, string(res.YAML), "s3cr3t-value")
	buildYAML, err := os.ReadFile(res.ComposeFile)
	require.NoError(t, err)
	require.Contains(t, string(buildYAML), "${DB_PASSWORD}")
	require.NotContains(t, string(buildYAML), "s3cr3t-value")
	require.NoFileExists(t, filepath.Join(filepath.Dir(res.ComposeFile), "secrets", "db_password"))
}

func TestBuildSecretFileAndEnvironmentConflict(t *testing.T) {
	cwd := t.TempDir()
	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: conflict
services:
  app:
    image: nginx:1.27
    secrets: [db_password]
secrets:
  db_password:
    file: ./octocompose/secrets/db_password
    environment: "DB_PASSWORD"
`)

	_, err := render.Build(context.Background(), render.Options{
		Cwd:    cwd,
		Target: "default@incus",
	})
	require.ErrorIs(t, err, render.ErrSecretSourceConflict)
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
	charts: [{
		chart: "../charts/apps/penpot/v2.5.4/r1"
		values: {
			public_uri: "https://penpot.example.com"
			smtp: host: "mail.example.com"
		}
	}]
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
  charts:
    - chart: ../charts/apps/penpot/v2.5.4/r1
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
  charts:
    - chart: ./does-not-exist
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
  charts:
    - chart: github.com/octocompose/charts/apps/penpot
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
    file: ./octocompose/secrets/missing_pw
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
    file: ./octocompose/secrets/pw
`)
		writeFile(t, filepath.Join(cwd, "octocompose", "secrets", "pw"), "plain")
		writeFile(t, filepath.Join(cwd, "octocompose", "secrets", "pw.age"), "enc")

		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@incus",
		})
		require.ErrorIs(t, err, secrets.ErrAmbiguousSecret)
		require.NoDirExists(t, filepath.Join(cwd, "builds"))
	})
}

func TestBuildPinnedSignedRemoteChart(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))

	pemBlock, err := ssh.MarshalPrivateKey(priv, "")
	require.NoError(t, err)
	keyPath := filepath.Join(t.TempDir(), "signing_key")
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(pemBlock), 0o600))

	// Create a real local Git chart repo with an SSH-signed commit and signing/ entries.
	repoDir := t.TempDir()
	setupLocalChartRepo(t, repoDir)
	keyUUID := uuid.New().String()
	for _, role := range []string{"maintainer", "signer"} {
		keyDir := filepath.Join(repoDir, "signing", role, keyUUID, "1")
		require.NoError(t, os.MkdirAll(keyDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(keyDir, "key.pub"), []byte(pubLine+"\n"), 0o644))
	}

	runGit := func(args ...string) string {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = repoDir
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
	signersHash := testutil.SigningHash(t, repoDir, rev)

	// Set up deployment pinned to the signed commit with repos.rewrite pointing to the local repo.
	deployDir := t.TempDir()
	writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: pinned-penpot
x-octocompose:
  charts:
    - chart: github.com/octocompose/charts/apps/penpot
      values:
        public_uri: https://penpot.example.com
        smtp:
          host: mail.example.com
  octoctl:
    repos:
      rewrite:
        github.com/octocompose/charts: `+repoDir+`
`)
	require.NoError(t, shared.WriteSourcePin(deployDir, "github.com/octocompose/charts", shared.SourcePin{
		URL:         "https://github.com/octocompose/charts.git",
		Branch:      "main",
		Revision:    rev,
		SignersHash: octogit.Hash(signersHash),
	}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/penpot", shared.Version{
		Semver:   "v2.5.4",
		Revision: 1,
	}))

	cacheDir := t.TempDir()

	// Wrong SignersHash must fail verification.
	require.NoError(t, shared.WriteSourcePin(deployDir, "github.com/octocompose/charts", shared.SourcePin{
		URL:         "https://github.com/octocompose/charts.git",
		Branch:      "main",
		Revision:    rev,
		SignersHash: octogit.Hash("0000000000000000000000000000000000000000"),
	}))
	_, err = render.Build(context.Background(), render.Options{
		Cwd:      deployDir,
		Target:   "default@incus",
		CacheDir: cacheDir,
		DryRun:   true,
	})
	require.Error(t, err)

	// Correct SignersHash -> render succeeds.
	require.NoError(t, shared.WriteSourcePin(deployDir, "github.com/octocompose/charts", shared.SourcePin{
		URL:         "https://github.com/octocompose/charts.git",
		Branch:      "main",
		Revision:    rev,
		SignersHash: octogit.Hash(signersHash),
	}))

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

func setupChartWithExtensions(t *testing.T, root string) string {
	t.Helper()

	writeFile(t, filepath.Join(root, "cue.mod", "module.cue"), `
module: "github.com/octocompose/charts"
language: {
	version: "v0.18.0"
}
`)
	writeFile(t, filepath.Join(root, "packages", "library", "clamav", "v1", "clamav.cue"), `
package clamav

#Service: {
	image: *"docker.io/clamav/clamav:1.4" | string
	...
}
`)

	appDir := filepath.Join(root, "apps", "opencloud", "v1.0.0", "r1")
	writeFile(t, filepath.Join(appDir, "chart.cue"), `
package opencloud

meta: {
	name:       "opencloud"
	appVersion: "1.0.0"
	extensions: {
		collabora: {
			description: "Collabora Online office suite"
			default:     true
		}
		clamav: {
			description: "ClamAV antivirus scanner"
		}
		"web/drawio": {
			description: "Draw.io web extension"
		}
	}
}
`)
	writeFile(t, filepath.Join(appDir, "config.cue"), `
package opencloud

values: {
	domain: string
}
`)
	writeFile(t, filepath.Join(appDir, "services.cue"), `
package opencloud

import "strings"

_opencloudVolumes: base: "opencloud-data:/var/lib/opencloud"
_opencloudServices: notifications: true

volumes: "opencloud-data": {}

services: opencloud: {
	image: *"docker.io/opencloudeu/opencloud-rolling:1.0.0" | string
	volumes: [for _, v in _opencloudVolumes {v}]
	environment: {
		OC_DOMAIN:                 values.domain
		START_ADDITIONAL_SERVICES: strings.Join([for k, enabled in _opencloudServices if enabled {k}], ",")
	}
}
`)
	// Extension: collabora (with @if(incus) overlay and extra values)
	writeFile(t, filepath.Join(appDir, "extensions", "collabora", "collabora.cue"), `
package opencloud

values: collabora: {
	domain: string
}

services: collabora: {
	image: *"docker.io/collabora/code:24.04" | string
	environment: {
		domain: values.collabora.domain
	}
}
`)
	writeFile(t, filepath.Join(appDir, "extensions", "collabora", "collabora.incus.cue"), `
@if(incus)

package opencloud

services: collabora: "x-incus": profiles: ["collabora"]
`)
	// Extension: clamav (imports library/, contributes to hidden structs + secret)
	writeFile(t, filepath.Join(appDir, "extensions", "clamav", "clamav.cue"), `
package opencloud

import cl "github.com/octocompose/charts/packages/library/clamav/v1:clamav"

_opencloudVolumes: clamav: "clamav-socket:/var/run/clamav"
_opencloudServices: antivirus: true

volumes: "clamav-socket": {}

secrets: clamav_token: {
	file: *"./octocompose/secrets/clamav_token" | string
	"x-octocompose": generate: "hex:16"
}

services: clamav: cl.#Service & {
	secrets: ["clamav_token"]
}
`)
	// Extension: nested web/drawio with shared parent file in extensions/web/
	writeFile(t, filepath.Join(appDir, "extensions", "web", "shared.cue"), `
package opencloud

_opencloudServices: web_extensions: true
`)
	writeFile(t, filepath.Join(appDir, "extensions", "web", "drawio", "drawio.cue"), `
package opencloud

services: drawio: {
	image: *"docker.io/jgraph/drawio:latest" | string
}
`)
	// Ignored files/dirs under extensions/
	writeFile(t, filepath.Join(appDir, "extensions", ".hidden", "ignored.cue"), `package ignored`)
	writeFile(t, filepath.Join(appDir, "extensions", "_internal", "ignored.cue"), `package ignored`)
	writeFile(t, filepath.Join(appDir, "extensions", "only_tests", "foo_test.cue"), `package opencloud`)

	return appDir
}

func TestDiscoverExtensions(t *testing.T) {
	noExtDir := t.TempDir()
	exts, err := render.DiscoverExtensions(noExtDir)
	require.NoError(t, err)
	require.Nil(t, exts)

	repoRoot := t.TempDir()
	appDir := setupChartWithExtensions(t, repoRoot)

	exts, err = render.DiscoverExtensions(appDir)
	require.NoError(t, err)
	// extensions/web/ has shared.cue so it is also discovered; grouping-only dirs are skipped.
	require.Equal(t, []string{"clamav", "collabora", "web", "web/drawio"}, exts)

	// Grouping-only directory without .cue files is skipped.
	groupOnlyDir := t.TempDir()
	writeFile(t, filepath.Join(groupOnlyDir, "extensions", "web", "unzip", "unzip.cue"), `package app`)
	exts, err = render.DiscoverExtensions(groupOnlyDir)
	require.NoError(t, err)
	require.Equal(t, []string{"web/unzip"}, exts)

	// Non-directory extensions file returns an error.
	badExtDir := t.TempDir()
	writeFile(t, filepath.Join(badExtDir, "extensions"), "not a dir")
	_, err = render.DiscoverExtensions(badExtDir)
	require.Error(t, err)
}

func TestBuildChartWithExtensions(t *testing.T) {
	base := t.TempDir()
	appDir := setupChartWithExtensions(t, filepath.Join(base, "charts"))

	// 1. Base chart without extensions ignores extensions/ (even though collabora requires values.collabora.domain).
	baseDeploy := filepath.Join(base, "base-deploy")
	writeFile(t, filepath.Join(baseDeploy, "compose.yaml"), `
name: my-cloud
x-octocompose:
  charts:
    - chart: `+appDir+`
      values:
        domain: cloud.example.com
`)
	res, err := render.Build(context.Background(), render.Options{
		Cwd:    baseDeploy,
		Target: "default@docker",
		DryRun: true,
	})
	require.NoError(t, err)
	require.Contains(t, string(res.YAML), "OC_DOMAIN: cloud.example.com")
	require.Contains(t, string(res.YAML), "START_ADDITIONAL_SERVICES: notifications")
	require.NotContains(t, string(res.YAML), "collabora:")
	require.NotContains(t, string(res.YAML), "clamav:")

	// 2. Multiple extensions (collabora + clamav + web/drawio) unify in one instance.
	fullDeploy := filepath.Join(base, "full-deploy")
	writeFile(t, filepath.Join(fullDeploy, "compose.yaml"), `
name: full-cloud
x-octocompose:
  charts:
    - chart: `+appDir+`
      extensions:
        - collabora
        - clamav
        - web/drawio
      values:
        domain: cloud.example.com
        collabora:
          domain: office.example.com
`)
	incusRes, err := render.Build(context.Background(), render.Options{
		Cwd:    fullDeploy,
		Target: "default@incus",
		DryRun: true,
	})
	require.NoError(t, err)
	incusYAML := string(incusRes.YAML)
	require.Contains(t, incusYAML, "collabora:")
	require.Contains(t, incusYAML, "domain: office.example.com")
	require.Contains(t, incusYAML, "x-incus:")
	require.Contains(t, incusYAML, "clamav:")
	require.Contains(t, incusYAML, "drawio:")
	require.Contains(t, incusYAML, "clamav-socket:/var/run/clamav")
	require.Contains(t, incusYAML, "opencloud-data:/var/lib/opencloud")
	require.Contains(t, incusYAML, "antivirus")
	require.Contains(t, incusYAML, "notifications")
	require.Contains(t, incusYAML, "web_extensions")

	// Podman target omits @if(incus) overlay inside collabora extension.
	podmanRes, err := render.Build(context.Background(), render.Options{
		Cwd:    fullDeploy,
		Target: "default@podman",
		DryRun: true,
	})
	require.NoError(t, err)
	require.NotContains(t, string(podmanRes.YAML), "x-incus:")

	// 3. Unselected extension with @if(incus) does not break other extensions on incus target.
	clamavOnly := filepath.Join(base, "clamav-only")
	writeFile(t, filepath.Join(clamavOnly, "compose.yaml"), `
name: clamav-cloud
x-octocompose:
  charts:
    - chart: `+appDir+`
      extensions:
        - clamav
      values:
        domain: cloud.example.com
`)
	clamRes, err := render.Build(context.Background(), render.Options{
		Cwd:    clamavOnly,
		Target: "default@incus",
		DryRun: true,
	})
	require.NoError(t, err)
	require.Contains(t, string(clamRes.YAML), "clamav:")
	require.NotContains(t, string(clamRes.YAML), "collabora:")

	// 4. Standalone chart without cue.mod works with extensions.
	standaloneChart := filepath.Join(base, "standalone-chart")
	writeFile(t, filepath.Join(standaloneChart, "chart.cue"), `
package simple
meta: name: "simple"
services: app: image: "nginx:1.27"
`)
	writeFile(t, filepath.Join(standaloneChart, "extensions", "sidecar", "sidecar.cue"), `
package simple
services: sidecar: image: "busybox:1.36"
`)
	standaloneDeploy := filepath.Join(base, "standalone-deploy")
	writeFile(t, filepath.Join(standaloneDeploy, "compose.yaml"), `
name: simple-app
x-octocompose:
  charts:
    - chart: `+standaloneChart+`
      extensions:
        - sidecar
`)
	sRes, err := render.Build(context.Background(), render.Options{
		Cwd:    standaloneDeploy,
		Target: "default@docker",
		DryRun: true,
	})
	require.NoError(t, err)
	require.Contains(t, string(sRes.YAML), "sidecar:")
}

func TestBuildChartExtensionErrors(t *testing.T) {
	base := t.TempDir()
	appDir := setupChartWithExtensions(t, filepath.Join(base, "charts"))

	t.Run("unknown extension returns ErrUnknownExtension with available list", func(t *testing.T) {
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: bad-ext
x-octocompose:
  charts:
    - chart: `+appDir+`
      extensions: [collaobra]
      values:
        domain: cloud.example.com
`)
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@docker",
			DryRun: true,
		})
		require.ErrorIs(t, err, render.ErrUnknownExtension)
		require.Contains(t, err.Error(), "collabora")
	})

	t.Run("duplicate extension is rejected", func(t *testing.T) {
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: dup-ext
x-octocompose:
  charts:
    - chart: `+appDir+`
      extensions: [clamav, clamav]
      values:
        domain: cloud.example.com
`)
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@docker",
			DryRun: true,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "duplicate")
	})

	t.Run("path traversal in extension name is rejected", func(t *testing.T) {
		for _, bad := range []string{"../other", "/abs", "a\\b", "", "clamav/"} {
			cwd := t.TempDir()
			writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: bad-path
x-octocompose:
  charts:
    - chart: `+appDir+`
      extensions: ["`+strings.ReplaceAll(bad, `\`, `\\`)+`"]
      values:
        domain: cloud.example.com
`)
			_, err := render.Build(context.Background(), render.Options{
				Cwd:    cwd,
				Target: "default@docker",
				DryRun: true,
			})
			require.Error(t, err, "ext=%q", bad)
		}
	})

	t.Run("wrong package name in extension fails", func(t *testing.T) {
		badChart := t.TempDir()
		writeFile(t, filepath.Join(badChart, "chart.cue"), `
package myapp
meta: name: "myapp"
services: app: image: "nginx:1.27"
`)
		writeFile(t, filepath.Join(badChart, "extensions", "wrongpkg", "wrong.cue"), `
package otherpkg
services: extra: image: "busybox:1.36"
`)
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: wrong-pkg
x-octocompose:
  charts:
    - chart: `+badChart+`
  extensions: [wrongpkg]
`)
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@docker",
			DryRun: true,
		})
		require.Error(t, err)
	})

	t.Run("legacy top-level extensions is rejected with the migration message", func(t *testing.T) {
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: no-chart
x-octocompose:
  extensions: [collabora]
services:
  app:
    image: nginx:1.27
`)
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    cwd,
			Target: "default@docker",
			DryRun: true,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "x-octocompose.extensions was replaced by per-chart extensions")
	})
}

func TestBuildYAMLWithInclude(t *testing.T) {
	cwd := t.TempDir()
	writeFile(t, filepath.Join(cwd, "monitoring.yaml"), `
services:
  prometheus:
    image: prom/prometheus:v2
    volumes:
      - ./prom.yml:/etc/prometheus/prometheus.yml:ro
`)
	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: with-include
include:
  - ./monitoring.yaml
services:
  app:
    image: nginx:1.27
`)

	res, err := render.Build(context.Background(), render.Options{
		Cwd:    cwd,
		Target: "default@docker",
		DryRun: true,
	})
	require.NoError(t, err)
	out := string(res.YAML)
	require.NotContains(t, out, "include:")
	require.Contains(t, out, "prometheus:")
	require.Contains(t, out, filepath.Join(cwd, "prom.yml")+":/etc/prometheus/prometheus.yml:ro")
}

// runtimeChart writes a standalone chart whose forge service appears only when
// the rendering octoctl carries the "forge" runtime extension.
func runtimeChart(t *testing.T, dir string) string {
	t.Helper()

	writeFile(t, filepath.Join(dir, "chart.cue"), `
package forge

import "list"

meta: name: "forge"

octoctl: extensions: *[] | [...string]

values: domain: string | *"forge.example.com"

services: web: image: "example.com/web:1"

if list.Contains(octoctl.extensions, "forge") {
	services: forge: {
		image:       "example.com/forge:1"
		environment: FORGE_DOMAIN: values.domain
	}
}
`)
	return dir
}

func TestBuildRuntimeExtensions(t *testing.T) {
	base := t.TempDir()
	chartDir := runtimeChart(t, filepath.Join(base, "chart"))

	deployDir := filepath.Join(base, "deploy")
	writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: runtime-app
x-octocompose:
  charts:
    - chart: `+chartDir+`
`)

	// An octoctl built with the name renders the gated service, and the
	// handshake itself never reaches the Compose output.
	res, err := render.Build(context.Background(), render.Options{
		Cwd:               deployDir,
		Target:            "default@docker",
		DryRun:            true,
		RuntimeExtensions: []string{"forge"},
	})
	require.NoError(t, err)
	require.Contains(t, string(res.YAML), "example.com/forge:1")
	require.Contains(t, string(res.YAML), "FORGE_DOMAIN: forge.example.com")
	require.NotContains(t, string(res.YAML), "octoctl")
	require.NotContains(t, string(res.YAML), "extensions")

	// An octoctl without it renders the chart without the gated service, and
	// still without an error: the chart declares the *[] default.
	plain, err := render.Build(context.Background(), render.Options{
		Cwd:    deployDir,
		Target: "default@docker",
		DryRun: true,
	})
	require.NoError(t, err)
	require.Contains(t, string(plain.YAML), "example.com/web:1")
	require.NotContains(t, string(plain.YAML), "example.com/forge")

	// A name octoctl does not carry is not the same as no name at all.
	other, err := render.Build(context.Background(), render.Options{
		Cwd:               deployDir,
		Target:            "default@docker",
		DryRun:            true,
		RuntimeExtensions: []string{"another-name"},
	})
	require.NoError(t, err)
	require.NotContains(t, string(other.YAML), "example.com/forge")
}

func TestBuildRuntimeExtensionDeadKey(t *testing.T) {
	base := t.TempDir()
	chartDir := filepath.Join(base, "chart")
	writeFile(t, filepath.Join(chartDir, "chart.cue"), `
package deadkey

meta: name: "deadkey"

octoctl: operator: "incus"

services: web: image: "example.com/web:1"
`)

	deployDir := filepath.Join(base, "deploy")
	writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: dead-key
x-octocompose:
  charts:
    - chart: `+chartDir+`
`)

	// #Octoctl is shared with the user side, so a chart can write any of its
	// fields; liftCompose copies only the Compose keys, so this one is dropped.
	res, err := render.Build(context.Background(), render.Options{
		Cwd:               deployDir,
		Target:            "default@docker",
		DryRun:            true,
		RuntimeExtensions: []string{"forge"},
	})
	require.NoError(t, err)
	require.NotContains(t, string(res.YAML), "operator")
	require.NotContains(t, string(res.YAML), "octoctl")
}

func TestBuildRuntimeExtensionClaim(t *testing.T) {
	base := t.TempDir()
	chartDir := filepath.Join(base, "chart")
	writeFile(t, filepath.Join(chartDir, "chart.cue"), `
package claim

meta: name: "claim"

octoctl: extensions: ["forge"]

services: web: image: "example.com/web:1"
`)

	deployDir := filepath.Join(base, "deploy")
	writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: claimed
x-octocompose:
  charts:
    - chart: `+chartDir+`
`)

	// Claiming a name the binary carries is a match, not an override.
	_, err := render.Build(context.Background(), render.Options{
		Cwd:               deployDir,
		Target:            "default@docker",
		DryRun:            true,
		RuntimeExtensions: []string{"forge"},
	})
	require.NoError(t, err)

	// Claiming a name the binary lacks fails instead of silently rendering.
	_, err = render.Build(context.Background(), render.Options{
		Cwd:    deployDir,
		Target: "default@docker",
		DryRun: true,
	})
	require.ErrorContains(t, err, "incompatible list lengths")
}

func TestLoadChartDirGatedFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "chart.cue"), `
package gated

meta: name: "gated"

services: web: image: "example.com/web:1"
`)
	writeFile(t, filepath.Join(dir, "forge.cue"), `
@hasExtension("forge")

package gated

services: forge: image: "example.com/forge:1"
`)

	withForge, err := render.LoadChartDir(cuecontext.New(), dir, "", nil, []string{"forge"})
	require.NoError(t, err)
	require.True(t, withForge.LookupPath(cue.ParsePath("services.forge")).Exists())

	withoutForge, err := render.LoadChartDir(cuecontext.New(), dir, "", nil, nil)
	require.NoError(t, err)
	require.False(t, withoutForge.LookupPath(cue.ParsePath("services.forge")).Exists())
	require.True(t, withoutForge.LookupPath(cue.ParsePath("services.web")).Exists())

	// A file attribute gates the whole file; the same attribute on a field
	// cannot be gated, so it is an error rather than silence.
	writeFile(t, filepath.Join(dir, "misplaced.cue"), `
package gated

services: web: labels: region: "eu" @hasExtension("forge")
`)
	_, err = render.LoadChartDir(cuecontext.New(), dir, "", nil, []string{"forge"})
	require.ErrorContains(t, err, "@hasExtension gates a whole file, not a field")
}

func TestValidateChartDirRuntimeExtensions(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "chart.cue"), `
package optin

meta: name: "optin"

octoctl: extensions: *[] | [...string]

services: web: image: "example.com/web:1"
`)
	// Without the gate this file would conflict with chart.cue's meta.name;
	// the conflict is what shows whether the file was loaded.
	writeFile(t, filepath.Join(dir, "forge.cue"), `
@hasExtension("forge")

package optin

meta: name: "forge"
`)

	require.NoError(t, render.ValidateChartDir(dir, nil))

	err := render.ValidateChartDir(dir, []string{"forge"})
	require.ErrorContains(t, err, "conflicting values")
}
