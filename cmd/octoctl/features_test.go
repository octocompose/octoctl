package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
)

const testFeatureDefinition = `package feature

#Feature: {
	#Values: {
		services: [string]: {[string]: string | {[string]: string}}
	}
	#Service: {
		s: [string]: {[string]: string}
		out: {
			for target, sub in s {
				for k, v in sub {
					if k == "" {
						labels: {"\(target)": v}
					}
					if k != "" {
						labels: {"\(target).\(k)": v}
					}
				}
			}
		}
	}
	context?: {
		targets: [string]: {[string]: string}
	}
}
`

// testSecondFeature always emits one network annotation, so its overlay file
// exists without any values.
const testSecondFeature = `package feature

#Feature: {
	#Values: {}
	#Project: {
		out: networks: {second: {"x-incus": {"ipv4.nat": true}}}
	}
}
`

// featureValuesBlock builds the x-octocompose.octoctl.features section of
// the deployment compose: the incus-templated labels under
// <operator>@local, plus an empty activation block for each extra feature.
func featureValuesBlock(operator string, extra ...string) string {
	body := `x-octocompose:
  octoctl:
    features:
      incus-templated:
        ` + operator + `:
          local:
            targets:
              caddy-external: {}
              caddy-internal: {}
            values:
              services:
                web:
                  caddy-external: example.com,upstream=8080
                  caddy-internal:
                    "0.domain": example.com
`
	for _, name := range extra {
		body += "      " + name + ":\n        " + operator + ":\n          local: {}\n"
	}
	return body
}

// setupFeatureDeployment returns a deployment dir, its chart dir, and a
// global config path, with the features block the caller built via
// featureValuesBlock in the deployment compose. The fake engine logs its
// argv to engine.log.
func setupFeatureDeployment(t *testing.T, featuresYAML string) (string, string, string) {
	t.Helper()
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	workDir := t.TempDir()
	chartRepo := filepath.Join(workDir, "charts")
	chartDir := filepath.Join(chartRepo, "apps", "demo", "v1.0.0", "r1")
	write := func(path string, body string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}

	write(filepath.Join(chartRepo, "cue.mod", "module.cue"), "module: \"example.com/charts\"\nlanguage: version: \"v0.18.0\"\n")
	write(filepath.Join(chartDir, "chart.cue"), "package demo\n\nmeta: name: \"demo\"\n")
	write(filepath.Join(chartDir, "services.cue"), "package demo\n\nservices: web: image: *\"docker.io/library/nginx:1.27\" | string\n")
	write(filepath.Join(chartRepo, "features", "incus-templated", "r1", "feature.cue"), testFeatureDefinition)
	write(filepath.Join(chartRepo, "features", "zzz-second", "r1", "feature.cue"), testSecondFeature)

	deployDir := filepath.Join(workDir, "deploy")
	write(filepath.Join(deployDir, "compose.yaml"), "name: demo\n\n"+featuresYAML+fmt.Sprintf("  charts:\n    - chart: %s\n", chartDir))

	globalConfig := filepath.Join(workDir, "config.yaml")
	write(globalConfig, "")

	callLog := filepath.Join(deployDir, "engine.log")
	binDir := t.TempDir()
	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ]; then echo '[]'; exit 0; fi
printf '%s\n' "$*" >> "`+callLog+`"
`)
	path, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+path)

	return deployDir, chartDir, globalConfig
}

func runFeatureCmd(t *testing.T, deployDir string, globalConfig string, args ...string) string {
	t.Helper()

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(deployDir, args)
	eng.GlobalConfigPath = globalConfig
	eng.Out = &out
	eng.Err = &errBuf

	err := run(context.Background(), eng)
	require.NoError(t, err, errBuf.String())

	return out.String()
}

func TestOctoConfigShowAppliesFeatures(t *testing.T) {
	t.Setenv("INCUS_REMOTE", "")

	deployDir, _, globalConfig := setupFeatureDeployment(t, featureValuesBlock("incus"))
	out := runFeatureCmd(t, deployDir, globalConfig, "-o", "incus", "octo", "config", "show")

	require.Contains(t, out, "caddy-external: example.com,upstream=8080")
	require.Contains(t, out, "caddy-internal.0.domain: example.com")
}

func TestOctoDeployWritesOverlayBesideCompose(t *testing.T) {
	t.Setenv("INCUS_REMOTE", "")

	deployDir, _, globalConfig := setupFeatureDeployment(t, featureValuesBlock("incus"))
	require.NoError(t, os.RemoveAll(filepath.Join(deployDir, "engine.log")))
	runFeatureCmd(t, deployDir, globalConfig, "-o", "incus", "up", "-d")

	base, err := os.ReadFile(filepath.Join(deployDir, "builds", "default@incus", "demo", "compose.yaml"))
	require.NoError(t, err)
	require.NotContains(t, string(base), "labels:")

	overlay, err := os.ReadFile(filepath.Join(deployDir, "builds", "default@incus", "demo", "compose.incus-templated.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(overlay), "caddy-external: example.com,upstream=8080")
	require.Contains(t, string(overlay), "caddy-internal.0.domain: example.com")
}

func TestOctoDeployOperatorReceivesBaseThenOverlaysSorted(t *testing.T) {
	t.Setenv("INCUS_REMOTE", "")

	deployDir, _, globalConfig := setupFeatureDeployment(t, featureValuesBlock("incus", "zzz-second"))

	t.Run("up passes -f base -f overlays in sorted order", func(t *testing.T) {
		require.NoError(t, os.RemoveAll(filepath.Join(deployDir, "engine.log")))
		runFeatureCmd(t, deployDir, globalConfig, "-o", "incus", "up", "-d")

		calls := engineCalls(t, filepath.Join(deployDir, "engine.log"))
		require.Len(t, calls, 1)
		build := filepath.Join(deployDir, "builds", "default@incus", "demo")
		require.Contains(t, calls[0], "-f "+filepath.Join(build, "compose.yaml")+
			" -f "+filepath.Join(build, "compose.incus-templated.yaml")+
			" -f "+filepath.Join(build, "compose.zzz-second.yaml")+
			" --os-env --progress=json up -d")
	})

	t.Run("runtime classes reuse the rendered build with the same files", func(t *testing.T) {
		require.NoError(t, os.RemoveAll(filepath.Join(deployDir, "engine.log")))
		runFeatureCmd(t, deployDir, globalConfig, "-o", "incus", "ps")

		calls := engineCalls(t, filepath.Join(deployDir, "engine.log"))
		require.Len(t, calls, 1)
		require.Contains(t, calls[0], "compose.incus-templated.yaml")
		require.Contains(t, calls[0], "compose.zzz-second.yaml")
	})
}

func TestOctoDeployFeatureGatingByOperatorContext(t *testing.T) {
	t.Run("incus defaults to the local remote", func(t *testing.T) {
		t.Setenv("INCUS_REMOTE", "")
		t.Setenv("DOCKER_CONTEXT", "decoy")

		deployDir, _, globalConfig := setupFeatureDeployment(t, featureValuesBlock("incus"))
		runFeatureCmd(t, deployDir, globalConfig, "-o", "incus", "up", "-d")

		_, err := os.Stat(filepath.Join(deployDir, "builds", "default@incus", "demo", "compose.incus-templated.yaml"))
		require.NoError(t, err)
	})

	t.Run("other operators' contexts do not gate", func(t *testing.T) {
		t.Setenv("INCUS_REMOTE", "")
		t.Setenv("DOCKER_CONTEXT", "local")

		deployDir, _, globalConfig := setupFeatureDeployment(t, featureValuesBlock("docker"))
		runFeatureCmd(t, deployDir, globalConfig, "-o", "incus", "up", "-d")

		require.NoFileExists(t, filepath.Join(deployDir, "builds", "default@incus", "demo", "compose.incus-templated.yaml"))
		base, err := os.ReadFile(filepath.Join(deployDir, "builds", "default@incus", "demo", "compose.yaml"))
		require.NoError(t, err)
		require.NotContains(t, string(base), "labels:")
	})

	t.Run("unmatched context stays inert", func(t *testing.T) {
		t.Setenv("INCUS_REMOTE", "prod")

		deployDir, _, globalConfig := setupFeatureDeployment(t, featureValuesBlock("incus"))
		runFeatureCmd(t, deployDir, globalConfig, "-o", "incus", "up", "-d")

		require.NoFileExists(t, filepath.Join(deployDir, "builds", "default@incus", "demo", "compose.incus-templated.yaml"))
	})
}

func TestOctoUpDropsOverlayOfDeactivatedFeature(t *testing.T) {
	t.Setenv("INCUS_REMOTE", "")

	deployDir, chartDir, globalConfig := setupFeatureDeployment(t, featureValuesBlock("incus"))
	runFeatureCmd(t, deployDir, globalConfig, "-o", "incus", "up", "-d")
	overlay := filepath.Join(deployDir, "builds", "default@incus", "demo", "compose.incus-templated.yaml")
	require.FileExists(t, overlay)

	// Deactivate the feature by removing its block, then re-render: no
	// cleanup step, the next render simply stops writing the overlay.
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(
		fmt.Sprintf("name: demo\n\nx-octocompose:\n  charts:\n    - chart: %s\n", chartDir)), 0o600))
	runFeatureCmd(t, deployDir, globalConfig, "-o", "incus", "up", "-d")

	require.NoFileExists(t, overlay)
	base, err := os.ReadFile(filepath.Join(deployDir, "builds", "default@incus", "demo", "compose.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(base), "image: docker.io/library/nginx:1.27")
}
