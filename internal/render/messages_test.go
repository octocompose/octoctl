package render_test

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/render"
)

func TestMessagesCollectionAndValidation(t *testing.T) {
	t.Run("chart diagnostics: warnings, conditional warnings, interpolated info, service deprecations, and ValidateChartDir", func(t *testing.T) {
		root := t.TempDir()
		chartDir := filepath.Join(root, "chart")
		writeFile(t, filepath.Join(chartDir, "cue.mod", "module.cue"), `module: "example.com/test"
language: version: "v0.18.0"
`)
		writeFile(t, filepath.Join(chartDir, "chart.cue"), `package demo
meta: {
	name: "demo"
	appVersion: "1.0.0"
}
values: {
	admin: *false | bool
	prefix: *"" | string
}
diagnostics: {
	warnings: [
		"a",
		"b",
		"a",
		if values.admin {
			"Disable \"Allow user sign up\" (admin settings) right after creating your user."
		},
	]
	deprecations: ["chart-level deprecation", "dup deprecation"]
	info: ["Point your clients' DNS at \(values.prefix)dnscrypt-proxy."]
}
services: {
	z_svc: {
		image: "docker.io/example/z:1"
		"x-octocompose": deprecated: "z service is deprecated"
	}
	a_svc: {
		image: "docker.io/example/a:1"
		"x-octocompose": deprecated: "a service is deprecated"
	}
	dup_svc: {
		image: "docker.io/example/dup:1"
		"x-octocompose": deprecated: "dup deprecation"
	}
}
`)

		require.NoError(t, render.ValidateChartDir(chartDir, nil))

		deployAdmin := filepath.Join(root, "deploy-admin")
		writeFile(t, filepath.Join(deployAdmin, "compose.yaml"), `
name: pdns-demo
x-octocompose:
  charts:
    - chart: `+chartDir+`
      values:
        admin: true
        prefix: dns-
`)

		res, err := render.Build(context.Background(), render.Options{
			Cwd:    deployAdmin,
			Target: "default@incus",
			DryRun: true,
		})
		require.NoError(t, err)
		require.Equal(t, []string{
			"a",
			"b",
			`Disable "Allow user sign up" (admin settings) right after creating your user.`,
		}, res.Warnings)
		require.Equal(t, []string{
			"chart-level deprecation",
			"dup deprecation",
			"a service is deprecated",
			"z service is deprecated",
		}, res.Deprecations)
		require.Equal(t, []string{
			"Point your clients' DNS at dns-dnscrypt-proxy.",
		}, res.Info)

		yamlStr := string(res.YAML)
		require.NotContains(t, yamlStr, "Allow user sign up")
		require.NotContains(t, yamlStr, "dnscrypt-proxy")
		require.Contains(t, yamlStr, "a service is deprecated")

		deployNoAdmin := filepath.Join(root, "deploy-no-admin")
		writeFile(t, filepath.Join(deployNoAdmin, "compose.yaml"), `
name: pdns-demo
x-octocompose:
  charts:
    - chart: `+chartDir+`
      values:
        admin: false
`)

		resNoAdmin, err := render.Build(context.Background(), render.Options{
			Cwd:    deployNoAdmin,
			Target: "default@incus",
			DryRun: true,
		})
		require.NoError(t, err)
		require.Equal(t, []string{"a", "b"}, resNoAdmin.Warnings)
		require.Equal(t, []string{"Point your clients' DNS at dnscrypt-proxy."}, resNoAdmin.Info)
	})

	t.Run("package tag deprecation marker surfaces without app-side lines", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "cue.mod", "module.cue"), `module: "example.com/charts"
language: version: "v0.18.0"
`)
		writeFile(t, filepath.Join(root, "packages", "library", "mariadb", "package.cue"), `package mariadb
tags: {
	"v12": {
		image: "docker.io/library/mariadb:12"
		"x-octocompose": deprecated: "MariaDB 12.x is EOL upstream; bind tag \"v13\"."
	}
}
`)
		appDir := filepath.Join(root, "apps", "blog", "v1.0.0", "r1")
		writeFile(t, filepath.Join(appDir, "chart.cue"), `package blog
import mb "example.com/charts/packages/library/mariadb"
meta: name: "blog"
values: prefix: *"" | string
services: "\(values.prefix)mariadb": mb.tags."v12" & {
	restart: "unless-stopped"
}
`)

		deployDir := filepath.Join(root, "deploy")
		writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: blog
x-octocompose:
  charts:
    - chart: `+appDir+`
      values:
        prefix: app-
`)

		res, err := render.Build(context.Background(), render.Options{
			Cwd:    deployDir,
			Target: "default@incus",
			DryRun: true,
		})
		require.NoError(t, err)
		require.Nil(t, res.Warnings)
		require.Equal(t, []string{`MariaDB 12.x is EOL upstream; bind tag "v13".`}, res.Deprecations)
		require.Nil(t, res.Info)
	})

	t.Run("duplicate message across two charts printed once", func(t *testing.T) {
		root := t.TempDir()
		chartA := filepath.Join(root, "chart-a")
		chartB := filepath.Join(root, "chart-b")
		for _, spec := range []struct {
			dir  string
			name string
			svc  string
		}{
			{chartA, "first", "svc_a"},
			{chartB, "second", "svc_b"},
		} {
			writeFile(t, filepath.Join(spec.dir, "cue.mod", "module.cue"), `module: "example.com/`+spec.name+`"
language: version: "v0.18.0"
`)
			writeFile(t, filepath.Join(spec.dir, "chart.cue"), `package `+spec.name+`
meta: name: "`+spec.name+`"
diagnostics: warnings: ["shared warning", "only `+spec.name+`"]
services: `+spec.svc+`: image: "docker.io/example/`+spec.svc+`:1"
`)
		}

		deployDir := filepath.Join(root, "deploy")
		writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: multi
x-octocompose:
  charts:
    - chart: `+chartA+`
    - chart: `+chartB+`
`)

		res, err := render.Build(context.Background(), render.Options{
			Cwd:    deployDir,
			Target: "default@incus",
			DryRun: true,
		})
		require.NoError(t, err)
		require.Equal(t, []string{"shared warning", "only first", "only second"}, res.Warnings)
	})

	t.Run("none declared returns nil slices and zero output", func(t *testing.T) {
		root := t.TempDir()
		chartDir := filepath.Join(root, "chart")
		writeFile(t, filepath.Join(chartDir, "cue.mod", "module.cue"), `module: "example.com/plain"
language: version: "v0.18.0"
`)
		writeFile(t, filepath.Join(chartDir, "chart.cue"), `package plain
meta: name: "plain"
services: web: image: "docker.io/library/nginx:1.27"
`)

		deployDir := filepath.Join(root, "deploy")
		writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: plain
x-octocompose:
  charts:
    - chart: `+chartDir+`
`)

		res, err := render.Build(context.Background(), render.Options{
			Cwd:    deployDir,
			Target: "default@incus",
			DryRun: true,
		})
		require.NoError(t, err)
		require.Nil(t, res.Warnings)
		require.Nil(t, res.Deprecations)
		require.Nil(t, res.Info)

		var buf bytes.Buffer
		require.NoError(t, render.PrintMessages(&buf, nil, res.Warnings, res.Deprecations, res.Info))
		require.Empty(t, buf.String())
	})

	t.Run("user compose.cue bare warnings and diagnostics both rejected", func(t *testing.T) {
		badDir := t.TempDir()
		writeFile(t, filepath.Join(badDir, "compose.cue"), `package compose
name: "bad"
warnings: ["not allowed"]
services: web: image: "docker.io/library/nginx:1.27"
`)
		_, err := render.Build(context.Background(), render.Options{
			Cwd:    badDir,
			Target: "default@incus",
			DryRun: true,
		})
		require.Error(t, err)

		// diagnostics is a #Chart field, not a Compose Spec field; user
		// compose files validate against #ComposeSpec and reject it.
		diagDir := t.TempDir()
		writeFile(t, filepath.Join(diagDir, "compose.cue"), `package compose
name: "bad-diag"
diagnostics: warnings: ["not allowed either"]
services: web: image: "docker.io/library/nginx:1.27"
`)
		_, err = render.Build(context.Background(), render.Options{
			Cwd:    diagDir,
			Target: "default@incus",
			DryRun: true,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "diagnostics")
	})
}

func TestDiagnosticsErrorsAndRefuses(t *testing.T) {
	t.Run("errors severity fails the render", func(t *testing.T) {
		root := t.TempDir()
		chartDir := filepath.Join(root, "chart")
		writeFile(t, filepath.Join(chartDir, "cue.mod", "module.cue"), `module: "example.com/err"
language: version: "v0.18.0"
`)
		writeFile(t, filepath.Join(chartDir, "chart.cue"), `package err
meta: name: "err"
diagnostics: errors: ["something is wrong", "another problem"]
services: web: image: "docker.io/library/nginx:1.27"
`)

		deployDir := filepath.Join(root, "deploy")
		writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: err-test
x-octocompose:
  charts:
    - chart: `+chartDir+`
`)

		_, err := render.Build(context.Background(), render.Options{
			Cwd:    deployDir,
			Target: "default@incus",
			DryRun: true,
		})
		require.Error(t, err)
		require.ErrorIs(t, err, render.ErrDiagnostics)
		require.Contains(t, err.Error(), "something is wrong")
	})

	t.Run("refuses matching operator fails the render", func(t *testing.T) {
		root := t.TempDir()
		chartDir := filepath.Join(root, "chart")
		writeFile(t, filepath.Join(chartDir, "cue.mod", "module.cue"), `module: "example.com/refuse"
language: version: "v0.18.0"
`)
		writeFile(t, filepath.Join(chartDir, "chart.cue"), `package refuse
meta: name: "refuse"
diagnostics: refuses: {
	podman: "requires Incus storage"
	docker: "requires Incus storage"
}
services: web: image: "docker.io/library/nginx:1.27"
`)

		deployDir := filepath.Join(root, "deploy")
		writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: refuse-test
x-octocompose:
  charts:
    - chart: `+chartDir+`
`)

		_, err := render.Build(context.Background(), render.Options{
			Cwd:    deployDir,
			Target: "default@podman",
			DryRun: true,
		})
		require.Error(t, err)
		require.ErrorIs(t, err, render.ErrDiagnostics)
		require.Contains(t, err.Error(), "requires Incus storage")
		require.Contains(t, err.Error(), "podman")
	})

	t.Run("refuses non-matching operator succeeds", func(t *testing.T) {
		root := t.TempDir()
		chartDir := filepath.Join(root, "chart")
		writeFile(t, filepath.Join(chartDir, "cue.mod", "module.cue"), `module: "example.com/refuse"
language: version: "v0.18.0"
`)
		writeFile(t, filepath.Join(chartDir, "chart.cue"), `package refuse
meta: name: "refuse"
diagnostics: refuses: {
	podman: "requires Incus storage"
}
services: web: image: "docker.io/library/nginx:1.27"
`)

		deployDir := filepath.Join(root, "deploy")
		writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: refuse-test
x-octocompose:
  charts:
    - chart: `+chartDir+`
`)

		_, err := render.Build(context.Background(), render.Options{
			Cwd:    deployDir,
			Target: "default@incus",
			DryRun: true,
		})
		require.NoError(t, err)
	})

	t.Run("refuses conditional on values", func(t *testing.T) {
		root := t.TempDir()
		chartDir := filepath.Join(root, "chart")
		writeFile(t, filepath.Join(chartDir, "cue.mod", "module.cue"), `module: "example.com/cond"
language: version: "v0.18.0"
`)
		writeFile(t, filepath.Join(chartDir, "chart.cue"), `package cond
meta: name: "cond"
values: {
	storage_pool: *"" | string
}
diagnostics: {
	if values.storage_pool != "" {
		refuses: podman: "storage_pool requires Incus"
	}
}
services: web: image: "docker.io/library/nginx:1.27"
`)

		// Without storage_pool set, podman should work
		deployDir := filepath.Join(root, "deploy")
		writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: cond-test
x-octocompose:
  charts:
    - chart: `+chartDir+`
`)

		_, err := render.Build(context.Background(), render.Options{
			Cwd:    deployDir,
			Target: "default@podman",
			DryRun: true,
		})
		require.NoError(t, err)

		// With storage_pool set, podman should fail
		deployDir2 := filepath.Join(root, "deploy2")
		writeFile(t, filepath.Join(deployDir2, "compose.yaml"), `
name: cond-test
x-octocompose:
  charts:
    - chart: `+chartDir+`
      values:
        storage_pool: "fast"
`)

		_, err = render.Build(context.Background(), render.Options{
			Cwd:    deployDir2,
			Target: "default@podman",
			DryRun: true,
		})
		require.Error(t, err)
		require.ErrorIs(t, err, render.ErrDiagnostics)
		require.Contains(t, err.Error(), "storage_pool requires Incus")
	})

	t.Run("errors fail before warnings print", func(t *testing.T) {
		root := t.TempDir()
		chartDir := filepath.Join(root, "chart")
		writeFile(t, filepath.Join(chartDir, "cue.mod", "module.cue"), `module: "example.com/both"
language: version: "v0.18.0"
`)
		writeFile(t, filepath.Join(chartDir, "chart.cue"), `package both
meta: name: "both"
diagnostics: {
	errors: ["fatal problem"]
	warnings: ["just a warning"]
}
services: web: image: "docker.io/library/nginx:1.27"
`)

		deployDir := filepath.Join(root, "deploy")
		writeFile(t, filepath.Join(deployDir, "compose.yaml"), `
name: both-test
x-octocompose:
  charts:
    - chart: `+chartDir+`
`)

		_, err := render.Build(context.Background(), render.Options{
			Cwd:    deployDir,
			Target: "default@incus",
			DryRun: true,
		})
		require.Error(t, err)
		require.ErrorIs(t, err, render.ErrDiagnostics)
		require.Contains(t, err.Error(), "fatal problem")
	})
}
