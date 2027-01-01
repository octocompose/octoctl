package render_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/octocompose/octoctl/internal/render"
)

func TestBuildNormalizesOnlyLocalPaths(t *testing.T) {
	cwd := filepath.Join(t.TempDir(), "stack")
	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: paths
services:
  remote:
    image: x
    build:
      context: git@github.com:o/r.git
      additional_contexts:
        lib: ./lib
        base: docker-image://alpine:3
        app: service:local
    env_file: ~/x.env
    label_file: ./labels
    volumes:
      - type: bind
        source: ${DATA}
        target: /data
  listed:
    image: x
    build:
      context: ${CTX}
      additional_contexts: ["lib=./lib", "up=https://example.com/a.git"]
    label_file: [./a, /b]
  short:
    image: x
    build: github.com/o/r
  local:
    image: x
    build: app@2:x
    extends:
      file: common.yaml
      service: base
    develop:
      watch:
        - path: ./src
          action: rebuild
`)

	res, err := render.Build(context.Background(), render.Options{Cwd: cwd, Target: "default@docker", DryRun: true})
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, yaml.Unmarshal(res.YAML, &got))
	services := got["services"].(map[string]any)

	remote := services["remote"].(map[string]any)
	require.Equal(t, map[string]any{
		"context": "git@github.com:o/r.git",
		"additional_contexts": map[string]any{
			"lib": filepath.Join(cwd, "lib"), "base": "docker-image://alpine:3", "app": "service:local",
		},
	}, remote["build"])
	require.Equal(t, "~/x.env", remote["env_file"])
	require.Equal(t, filepath.Join(cwd, "labels"), remote["label_file"])
	require.Equal(t, "${DATA}", remote["volumes"].([]any)[0].(map[string]any)["source"])

	listed := services["listed"].(map[string]any)
	require.Equal(t, map[string]any{
		"context":             "${CTX}",
		"additional_contexts": []any{"lib=" + filepath.Join(cwd, "lib"), "up=https://example.com/a.git"},
	}, listed["build"])
	require.Equal(t, []any{filepath.Join(cwd, "a"), "/b"}, listed["label_file"])
	require.Equal(t, "github.com/o/r", services["short"].(map[string]any)["build"])

	local := services["local"].(map[string]any)
	require.Equal(t, filepath.Join(cwd, "app@2:x"), local["build"])
	require.Equal(t, filepath.Join(cwd, "common.yaml"), local["extends"].(map[string]any)["file"])
	watch := local["develop"].(map[string]any)["watch"].([]any)[0].(map[string]any)
	require.Equal(t, filepath.Join(cwd, "src"), watch["path"])
}

func TestBuildStepsGetRewritesAndPaths(t *testing.T) {
	cwd := filepath.Join(t.TempDir(), "stack")
	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: steps
x-octocompose:
  octoctl:
    registries:
      rewrite:
        docker.io: mirror.example.com
  lifecycle:
    steps:
      own:
        image: docker.io/library/busybox:1
        command: ["true"]
        volumes: ["./data:/data"]
      inherited:
        service: web
        command: ["true"]
    run:
      pre-upgrade: ["own", "inherited"]
services:
  web:
    image: docker.io/library/nginx:1
    volumes: ["./web:/web"]
`)
	res, err := render.Build(context.Background(), render.Options{Cwd: cwd, Target: "default@docker"})
	require.NoError(t, err)

	services := phaseServices(t, filepath.Join(res.BuildDir, "octo_phases", "pre-upgrade.yaml"))
	own := mapValue(t, services, "pre-upgrade-1")
	require.Equal(t, "mirror.example.com/library/busybox:1", scalar(t, own, "image"))
	require.Equal(t, filepath.Join(cwd, "data")+":/data", firstItem(t, own, "volumes"))
	inherited := mapValue(t, services, "pre-upgrade-2")
	require.Equal(t, "mirror.example.com/library/nginx:1", scalar(t, inherited, "image"))
	require.Equal(t, filepath.Join(cwd, "web")+":/web", firstItem(t, inherited, "volumes"))

	// A skip that names no declared step is a typo.
	writeFile(t, filepath.Join(cwd, "compose.yaml"), "x-octocompose:\n  skip: [\"nope/typo\"]\nname: steps\nservices: {web: {image: x}}\n")
	_, err = render.Build(context.Background(), render.Options{Cwd: cwd, Target: "default@docker"})
	require.ErrorContains(t, err, "nope/typo")
}
