package render_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/testutil"
)

// lifecycleChart writes a chart that declares one migration step for
// post-upgrade and a smoke test step, and returns its dir.
func lifecycleChart(t *testing.T, root string, name string) string {
	t.Helper()

	writeFile(t, filepath.Join(root, "charts", "cue.mod", "module.cue"), `
module: "example.com/charts"
language: {
	version: "v0.18.0"
}
`)

	dir := filepath.Join(root, "charts", name, "v1.0.0", "r1")
	writeFile(t, filepath.Join(dir, "chart.cue"), `
package `+name+`

meta: {
	name:       "`+name+`"
	appVersion: "1.0.0"
}

lifecycle: {
	steps: {
		migrate: {
			image:   "docker.io/library/busybox:1.36"
			volumes: ["data:/data"]
			command: ["sh", "-c", "touch /data/migrated"]
		}
		smoke: {
			service:     "`+name+`"
			command:     ["sh", "-c", "true"]
			networks:    ["default"]
			"depends_on": ["`+name+`"]
		}
	}
	run: {
		"post-upgrade": ["migrate"]
		test:           ["smoke"]
	}
}
`)
	writeFile(t, filepath.Join(dir, "services.cue"), `
package `+name+`

volumes: data: {}

services: `+name+`: {
	image:   "docker.io/library/nginx:1.27"
	volumes: ["data:/data"]
}
`)

	return dir
}

func TestBuildWritesPhaseFilesFromChartsAndDeployment(t *testing.T) {
	root := t.TempDir()
	chartDir := lifecycleChart(t, root, "alpha")

	cwd := filepath.Join(root, "deploy")
	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: phases-demo
x-octocompose:
  charts:
    - chart: `+chartDir+`
  lifecycle:
    steps:
      report:
        image:   "docker.io/library/busybox:1.36"
        volumes: ["data:/data"]
        command: ["sh", "-c", "ls /data"]
    run:
      "pre-delete": ["report", "alpha/smoke"]
  skip:
    - alpha/smoke
services:
  web:
    image: docker.io/library/nginx:1.27
    volumes: ["data:/data"]
volumes:
  data: {}
`)

	res, err := render.Build(context.Background(), render.Options{Cwd: cwd, Target: "default@docker"})
	require.NoError(t, err)

	// Chart declarations are collected first, then the deployment's, and skip
	// drops the address it names.
	require.Equal(t, []render.Step{
		{Phase: "post-upgrade", Address: "alpha/migrate", Service: "post-upgrade-1"},
		{Phase: "pre-delete", Address: "report", Service: "pre-delete-1"},
	}, res.Phases)

	phaseDir := filepath.Join(res.BuildDir, "octo_phases")
	require.FileExists(t, filepath.Join(phaseDir, "post-upgrade.yaml"))
	require.FileExists(t, filepath.Join(phaseDir, "pre-delete.yaml"))
	require.NoFileExists(t, filepath.Join(phaseDir, "pre-upgrade.yaml"))
	// The skipped chart step leaves its phase empty, so the phase has no file.
	require.NoFileExists(t, filepath.Join(phaseDir, "test.yaml"))

	postUpgrade := phaseServices(t, filepath.Join(phaseDir, "post-upgrade.yaml"))
	require.Equal(t, []string{"post-upgrade-1"}, serviceNames(postUpgrade))

	migrate := mapValue(t, postUpgrade, "post-upgrade-1")
	require.Equal(t, "no", scalar(t, migrate, "restart"))
	require.Equal(t, "docker.io/library/busybox:1.36", scalar(t, migrate, "image"))
	require.Equal(t, "data:/data", firstItem(t, migrate, "volumes"))
}

func TestBuildResolvesAStepThatInheritsFromAService(t *testing.T) {
	root := t.TempDir()
	chartDir := lifecycleChart(t, root, "alpha")

	cwd := filepath.Join(root, "deploy")
	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: phases-demo
x-octocompose:
  charts:
    - chart: `+chartDir+`
services:
  web:
    image: docker.io/library/nginx:1.27
`)

	res, err := render.Build(context.Background(), render.Options{Cwd: cwd, Target: "default@docker"})
	require.NoError(t, err)

	// The same step can serve two phases, and a step that inherits from a
	// service copies that service's image and volumes.
	require.Equal(t, []render.Step{
		{Phase: "post-upgrade", Address: "alpha/migrate", Service: "post-upgrade-1"},
		{Phase: "test", Address: "alpha/smoke", Service: "test-1"},
	}, res.Phases)

	smoke := mapValue(t, phaseServices(t, filepath.Join(res.BuildDir, "octo_phases", "test.yaml")), "test-1")
	require.Equal(t, "docker.io/library/nginx:1.27", scalar(t, smoke, "image"))
	require.Equal(t, "data:/data", firstItem(t, smoke, "volumes"))
	require.Nil(t, rawKey(smoke, "service"))
}

func TestBuildKeepsStepsOutOfTheRenderedComposeFile(t *testing.T) {
	root := t.TempDir()
	chartDir := lifecycleChart(t, root, "alpha")

	cwd := filepath.Join(root, "deploy")
	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: phases-demo
x-octocompose:
  charts:
    - chart: `+chartDir+`
services:
  web:
    image: docker.io/library/nginx:1.27
`)

	res, err := render.Build(context.Background(), render.Options{Cwd: cwd, Target: "default@docker"})
	require.NoError(t, err)

	composeYAML, err := os.ReadFile(res.ComposeFile)
	require.NoError(t, err)
	require.NotContains(t, string(composeYAML), "migrate")
	require.NotContains(t, string(composeYAML), "busybox")

	// A phase a chart stopped declaring does not survive the next render.
	stale := filepath.Join(res.BuildDir, "octo_phases", "pre-delete.yaml")
	require.NoError(t, os.WriteFile(stale, []byte("services: {}\n"), 0o600))

	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: phases-demo
services:
  web:
    image: docker.io/library/nginx:1.27
`)
	_, err = render.Build(context.Background(), render.Options{Cwd: cwd, Target: "default@docker"})
	require.NoError(t, err)
	require.NoDirExists(t, filepath.Join(res.BuildDir, "octo_phases"))
}

func TestBuildRejectsBrokenLifecycleDeclarations(t *testing.T) {
	base := `
name: phases-demo
services:
  web:
    image: docker.io/library/nginx:1.27
volumes:
  data: {}
`
	for _, tc := range []struct {
		name      string
		lifecycle string
		want      string
	}{
		{
			name: "run names a step nothing declares",
			lifecycle: `
  lifecycle:
    run:
      "post-upgrade": ["missing"]
`,
			want: "phase post-upgrade lists step missing",
		},
		{
			name: "step without an image",
			lifecycle: `
  lifecycle:
    steps:
      migrate:
        volumes: ["data:/data"]
        command: ["true"]
    run:
      "post-upgrade": ["migrate"]
`,
			want: "needs image and volumes",
		},
		{
			name: "service beside image",
			lifecycle: `
  lifecycle:
    steps:
      migrate:
        image:   "docker.io/library/busybox:1.36"
        service: web
        command: ["true"]
    run:
      "post-upgrade": ["migrate"]
`,
			want: "declares service beside image or volumes",
		},
		{
			name: "step listed twice in one phase",
			lifecycle: `
  lifecycle:
    steps:
      migrate:
        image:   "docker.io/library/busybox:1.36"
        volumes: ["data:/data"]
        command: ["true"]
    run:
      "post-upgrade": ["migrate", "migrate"]
`,
			want: "runs step migrate twice",
		},
		{
			name: "unknown phase name",
			lifecycle: `
  lifecycle:
    steps:
      migrate:
        image:   "docker.io/library/busybox:1.36"
        volumes: ["data:/data"]
        command: ["true"]
    run:
      "pre-deploy": ["migrate"]
`,
			want: "pre-deploy",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			writeFile(t, filepath.Join(cwd, "compose.yaml"), base+"x-octocompose:\n"+tc.lifecycle)

			_, err := render.Build(context.Background(), render.Options{Cwd: cwd, Target: "default@docker"})
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestBuildRejectsChartSkipAndUnknownService(t *testing.T) {
	t.Run("chart declares skip", func(t *testing.T) {
		root := t.TempDir()
		chartDir := lifecycleChart(t, root, "alpha")

		cwd := filepath.Join(root, "deploy")
		writeFile(t, filepath.Join(root, "charts", "alpha", "v1.0.0", "r1", "chart.cue"), `
package alpha

meta: name: "alpha"

"x-octocompose": skip: ["alpha/migrate"]
`)
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: phases-demo
x-octocompose:
  charts:
    - chart: `+chartDir+`
services:
  web:
    image: docker.io/library/nginx:1.27
`)
		_, err := render.Build(context.Background(), render.Options{Cwd: cwd, Target: "default@docker"})
		require.Error(t, err)
		require.Contains(t, err.Error(), "declare it at the chart's top level instead")
	})

	t.Run("chart declares lifecycle under x-octocompose", func(t *testing.T) {
		root := t.TempDir()
		chartDir := lifecycleChart(t, root, "alpha")

		cwd := filepath.Join(root, "deploy")
		writeFile(t, filepath.Join(root, "charts", "alpha", "v1.0.0", "r1", "chart.cue"), `
package alpha

meta: name: "alpha"

"x-octocompose": lifecycle: run: "post-upgrade": ["migrate"]
`)
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: phases-demo
x-octocompose:
  charts:
    - chart: `+chartDir+`
services:
  web:
    image: docker.io/library/nginx:1.27
`)
		_, err := render.Build(context.Background(), render.Options{Cwd: cwd, Target: "default@docker"})
		require.Error(t, err)
		require.Contains(t, err.Error(), "chart alpha declares x-octocompose.lifecycle")
	})

	t.Run("step inherits from a service the deployment does not define", func(t *testing.T) {
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: phases-demo
x-octocompose:
  lifecycle:
    steps:
      migrate:
        service: ghost
        command: ["true"]
    run:
      "post-upgrade": ["migrate"]
services:
  web:
    image: docker.io/library/nginx:1.27
`)
		_, err := render.Build(context.Background(), render.Options{Cwd: cwd, Target: "default@docker"})
		require.Error(t, err)
		require.Contains(t, err.Error(), `runs as service "ghost"`)
	})
}

func TestFixtureLifecycleRepoDeclaresTheProbe(t *testing.T) {
	chartDir := filepath.Join(testutil.RepoRoot(t), "test", "fixtures", "lifecycle-repo", "apps", "serve", "v1.0.0", "r1")

	cwd := t.TempDir()
	writeFile(t, filepath.Join(cwd, "compose.yaml"), `
name: serve-demo
x-octocompose:
  charts:
    - chart: `+chartDir+`
`)

	res, err := render.Build(context.Background(), render.Options{Cwd: cwd, Target: "default@docker"})
	require.NoError(t, err)
	require.Equal(t, []render.Step{
		{Phase: "post-upgrade", Address: "serve/probe", Service: "post-upgrade-1"},
	}, res.Phases)

	probe := mapValue(t, phaseServices(t, filepath.Join(res.BuildDir, "octo_phases", "post-upgrade.yaml")), "post-upgrade-1")
	require.Equal(t, "docker.io/library/busybox:1.36", scalar(t, probe, "image"))
	require.Contains(t, sequence(t, probe, "command"), "http://app:8080/")
}

// phaseServices decodes a phase file's services mapping.
func phaseServices(t *testing.T, path string) *yaml.Node {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var doc yaml.Node
	require.NoError(t, yaml.Unmarshal(data, &doc))

	root := doc.Content[0]
	require.NotNil(t, rawKey(root, "services"), "phase file carries services")
	require.Len(t, root.Content, 2, "phase file carries services and nothing else")

	return rawKey(root, "services")
}

func serviceNames(mapping *yaml.Node) []string {
	var names []string
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		names = append(names, mapping.Content[i].Value)
	}

	return names
}

func rawKey(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}

	return nil
}

func mapValue(t *testing.T, m *yaml.Node, key string) *yaml.Node {
	t.Helper()

	v := rawKey(m, key)
	require.NotNil(t, v, "missing key %q", key)
	require.Equal(t, yaml.MappingNode, v.Kind)

	return v
}

func scalar(t *testing.T, m *yaml.Node, key string) string {
	t.Helper()

	v := rawKey(m, key)
	require.NotNil(t, v, "missing key %q", key)

	return v.Value
}

func sequence(t *testing.T, m *yaml.Node, key string) []string {
	t.Helper()

	v := rawKey(m, key)
	require.NotNil(t, v, "missing key %q", key)
	require.Equal(t, yaml.SequenceNode, v.Kind)

	items := make([]string, 0, len(v.Content))
	for _, item := range v.Content {
		items = append(items, item.Value)
	}

	return items
}

func firstItem(t *testing.T, m *yaml.Node, key string) string {
	t.Helper()

	items := sequence(t, m, key)
	require.NotEmpty(t, items)

	return items[0]
}
