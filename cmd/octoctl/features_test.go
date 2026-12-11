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
	#Merge: {
		payload: [string]: {[string]: string}

		labels: {
			for target, sub in payload {
				for k, v in sub {
					if k == "" {
						"\(target)": v
					}
					if k != "" {
						"\(target).\(k)": v
					}
				}
			}
		}
	}
}
`

const testFeatureDeployment = `name: demo

x-octocompose:
  charts:
    - chart: %s
      values:
        features:
          incus-templated:
            web:
              caddy-external: example.com,upstream=8080
              caddy-internal:
                "0.domain": example.com
`

// setupFeatureDeployment returns a deployment dir and a global config path with
// the incus-templated feature declared for the default incus remote.
func setupFeatureDeployment(t *testing.T, targets string) (string, string) {
	t.Helper()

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

	deployDir := filepath.Join(workDir, "deploy")
	write(filepath.Join(deployDir, "compose.yaml"), fmt.Sprintf(testFeatureDeployment, chartDir))

	globalConfig := filepath.Join(workDir, "config.yaml")
	write(globalConfig, targets)

	return deployDir, globalConfig
}

func featureTargets(operator string, context string, targets ...string) string {
	body := "octoctl:\n  features:\n    incus-templated:\n      " + operator + ":\n        " + context + ":\n          targets:\n"
	for _, target := range targets {
		body += "            " + target + ": {}\n"
	}

	return body
}

func TestOctoConfigShowAppliesFeatures(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")
	t.Setenv("DOCKER_CONTEXT", "")

	deployDir, globalConfig := setupFeatureDeployment(t, featureTargets("incus", "local", "caddy-external", "caddy-internal"))

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(deployDir, []string{"-o", "incus", "octo", "config", "show"})
	eng.GlobalConfigPath = globalConfig
	eng.Out = &out
	eng.Err = &errBuf

	err := run(context.Background(), eng)
	require.NoError(t, err, errBuf.String())
	require.Contains(t, out.String(), "caddy-external: example.com,upstream=8080")
	require.Contains(t, out.String(), "caddy-internal.0.domain: example.com")
}

func TestOctoDeployUsesResolvedOperatorContext(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")

	binDir := t.TempDir()
	writeFakeBin(t, binDir, "incus-compose", "exit 0")
	t.Setenv("PATH", binDir)

	runDeploy := func(t *testing.T, deployDir string, globalConfig string) string {
		t.Helper()

		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(deployDir, []string{"-o", "incus", "up", "-d"})
		eng.GlobalConfigPath = globalConfig
		eng.Out = &out
		eng.Err = &errBuf

		err := run(context.Background(), eng)
		require.NoError(t, err, errBuf.String())

		rendered, err := os.ReadFile(filepath.Join(deployDir, "builds", "default@incus", "demo", "compose.yaml"))
		require.NoError(t, err)

		return string(rendered)
	}

	t.Run("incus defaults to the local remote", func(t *testing.T) {
		t.Setenv("INCUS_REMOTE", "")
		t.Setenv("DOCKER_CONTEXT", "decoy")

		deployDir, globalConfig := setupFeatureDeployment(t, featureTargets("incus", "local", "caddy-external", "caddy-internal"))
		require.Contains(t, runDeploy(t, deployDir, globalConfig), "caddy-external: example.com,upstream=8080")
	})

	t.Run("other operators' contexts do not gate", func(t *testing.T) {
		t.Setenv("INCUS_REMOTE", "")
		t.Setenv("DOCKER_CONTEXT", "local")

		deployDir, globalConfig := setupFeatureDeployment(t, featureTargets("docker", "local", "caddy-external"))
		require.NotContains(t, runDeploy(t, deployDir, globalConfig), "labels:")
	})

	t.Run("unmatched context stays inert", func(t *testing.T) {
		t.Setenv("INCUS_REMOTE", "prod")
		t.Setenv("DOCKER_CONTEXT", "")

		deployDir, globalConfig := setupFeatureDeployment(t, featureTargets("incus", "local", "caddy-external", "caddy-internal"))
		require.NotContains(t, runDeploy(t, deployDir, globalConfig), "labels:")
	})
}
