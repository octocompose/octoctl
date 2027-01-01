package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/octocompose/octoctl/internal/config"
)

func TestDiscover(t *testing.T) {
	t.Run("empty dir returns ErrNotFound", func(t *testing.T) {
		_, err := config.Discover(t.TempDir(), "incus")
		require.ErrorIs(t, err, config.ErrNotFound)
	})

	t.Run("prefers compose.yaml over docker-compose.yaml and picks operator overlay", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "docker-compose.yaml"), []byte("services: {}\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.incus.yaml"), []byte("services: {}\n"), 0o600))

		in, err := config.Discover(dir, "incus")
		require.NoError(t, err)
		require.Equal(t, config.FormatYAML, in.Format)
		require.Equal(t, filepath.Join(dir, "compose.yaml"), in.BaseFile)
		require.Equal(t, filepath.Join(dir, "compose.incus.yaml"), in.OverlayFile)

		inPodman, err := config.Discover(dir, "podman")
		require.NoError(t, err)
		require.Empty(t, inPodman.OverlayFile)
	})

	t.Run("discovers docker-compose.yml and matching overlay", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte("services: {}\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "docker-compose.podman.yml"), []byte("services: {}\n"), 0o600))

		in, err := config.Discover(dir, "podman")
		require.NoError(t, err)
		require.Equal(t, config.FormatYAML, in.Format)
		require.Equal(t, filepath.Join(dir, "docker-compose.yml"), in.BaseFile)
		require.Equal(t, filepath.Join(dir, "docker-compose.podman.yml"), in.OverlayFile)
	})

	t.Run("falls back to compose.cue", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.cue"), []byte("package app\n"), 0o600))

		in, err := config.Discover(dir, "incus")
		require.NoError(t, err)
		require.Equal(t, config.FormatCUE, in.Format)
		require.Equal(t, filepath.Join(dir, "compose.cue"), in.BaseFile)
		require.Empty(t, in.OverlayFile)
	})

	t.Run("ignores directories matching compose or overlay filenames", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, "compose.yaml"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.yml"), []byte("services: {}\n"), 0o600))
		require.NoError(t, os.Mkdir(filepath.Join(dir, "compose.incus.yml"), 0o750))

		in, err := config.Discover(dir, "incus")
		require.NoError(t, err)
		require.Equal(t, config.FormatYAML, in.Format)
		require.Equal(t, filepath.Join(dir, "compose.yml"), in.BaseFile)
		require.Empty(t, in.OverlayFile)
	})

	t.Run("ignores directory named compose.cue", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, "compose.cue"), 0o750))

		_, err := config.Discover(dir, "incus")
		require.ErrorIs(t, err, config.ErrNotFound)
	})
}

func TestGlobalConfigPath(t *testing.T) {
	cfgRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgRoot)

	got, err := config.GlobalConfigPath()
	require.NoError(t, err)
	require.Equal(t, filepath.Join(cfgRoot, "octocompose", "config.yaml"), got)
}

func TestLoadGlobalAndMerge(t *testing.T) {
	emptyPath, err := config.LoadGlobal("")
	require.NoError(t, err)
	require.Empty(t, emptyPath.Operator)

	missing, err := config.LoadGlobal(filepath.Join(t.TempDir(), "nonexistent.yaml"))
	require.NoError(t, err)
	require.Empty(t, missing.Operator)

	dir := t.TempDir()
	globalPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(globalPath, []byte(`
octoctl:
  operator: podman
  registries:
    rewrite:
      docker.io: harbor.example.com/dockerhub
      ghcr.io: harbor.example.com/ghcr
  repos:
    rewrite:
      github.com/octocompose/charts: git.internal/charts.git
  age:
    recipients:
      - age1base
    identities:
      - /etc/octocompose/id.txt
`), 0o600))

	global, err := config.LoadGlobal(globalPath)
	require.NoError(t, err)
	require.Equal(t, "podman", global.Operator)
	require.Equal(t, "harbor.example.com/dockerhub", global.Registries.Rewrite["docker.io"])

	override := config.Octoctl{
		Operator: "incus",
		Registries: config.RewriteConfig{
			Rewrite: map[string]string{
				"docker.io": "local.mirror/dockerhub",
			},
		},
		Age: config.AgeConfig{
			Recipients: []string{"age1override"},
			Identities: []string{"/custom/id.txt"},
		},
	}

	merged := config.MergeOctoctl(global, override)
	require.Equal(t, "incus", merged.Operator)
	require.Equal(t, "local.mirror/dockerhub", merged.Registries.Rewrite["docker.io"])
	require.Equal(t, "harbor.example.com/ghcr", merged.Registries.Rewrite["ghcr.io"])
	require.Equal(t, "git.internal/charts.git", merged.Repos.Rewrite["github.com/octocompose/charts"])
	require.Equal(t, []string{"age1override"}, merged.Age.Recipients)
	require.Equal(t, []string{"/custom/id.txt"}, merged.Age.Identities)
	// Base map and slices must not be mutated.
	require.Equal(t, "harbor.example.com/dockerhub", global.Registries.Rewrite["docker.io"])
	require.Equal(t, []string{"age1base"}, global.Age.Recipients)

	// Empty override preserves base values.
	preserved := config.MergeOctoctl(global, config.Octoctl{})
	require.Equal(t, "podman", preserved.Operator)
	require.Equal(t, []string{"age1base"}, preserved.Age.Recipients)
	require.Equal(t, []string{"/etc/octocompose/id.txt"}, preserved.Age.Identities)

	badPath := filepath.Join(dir, "bad.yaml")
	require.NoError(t, os.WriteFile(badPath, []byte(":\n  - [invalid"), 0o600))
	_, err = config.LoadGlobal(badPath)
	require.Error(t, err)
}

func TestLoadGlobalUnknownKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")

	for name, tc := range map[string]struct{ src, want string }{
		"missing octoctl level": {"operator: podman\n", "field operator not found"},
		"misspelled key":        {"octoctl:\n  operatr: podman\n", "field operatr not found"},
		"misspelled nested key": {"octoctl:\n  age:\n    recipient: [age1x]\n", "field recipient not found"},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(path, []byte(tc.src), 0o600))
			_, err := config.LoadGlobal(path)
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, path)
		})
	}

	for name, src := range map[string]string{
		"empty file":     "",
		"comments only":  "# nothing set\n",
		"feature values": "octoctl:\n  features:\n    any-name:\n      incus:\n        ctx: {anything: 1}\n",
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(path, []byte(src), 0o600))
			_, err := config.LoadGlobal(path)
			require.NoError(t, err)
		})
	}
}

func TestPeek(t *testing.T) {
	dir := t.TempDir()
	name, op := config.Peek(dir)
	require.Empty(t, name)
	require.Empty(t, op)

	// compose.cue extracts static name and x-octocompose.octoctl.operator.
	cueDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cueDir, "compose.cue"), []byte(`
package app

name: "cue-app"
"x-octocompose": octoctl: operator: "podman"
`), 0o600))
	name, op = config.Peek(cueDir)
	require.Equal(t, "cue-app", name)
	require.Equal(t, "podman", op)

	// Corrupt compose.cue returns empty without panicking.
	badCueDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(badCueDir, "compose.cue"), []byte("package bad\nname: {\n"), 0o600))
	name, op = config.Peek(badCueDir)
	require.Empty(t, name)
	require.Empty(t, op)

	// Corrupt YAML returns empty without panicking.
	badDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(badDir, "compose.yaml"), []byte("services: [unclosed"), 0o600))
	name, op = config.Peek(badDir)
	require.Empty(t, name)
	require.Empty(t, op)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(`
name: my-penpot
x-octocompose:
  octoctl:
    operator: incus
services:
  app:
    image: nginx
`), 0o600))

	name, op = config.Peek(dir)
	require.Equal(t, "my-penpot", name)
	require.Equal(t, "incus", op)
}

func TestMergeYAML(t *testing.T) {
	base := []byte(`
name: app
services:
  web:
    image: nginx:1.26
    ports:
      - "8080:80"
      - "8443:443"
    environment:
      A: "1"
      B: "2"
  db:
    image: postgres:15
`)
	overlay := []byte(`
services:
  web:
    image: nginx:1.27
    ports:
      - "9090:80"
    environment:
      B: "override"
      C: "3"
    x-incus:
      profiles:
        - default
`)

	out, err := config.MergeYAML(base, overlay)
	require.NoError(t, err)

	var parsed struct {
		Name     string `yaml:"name"`
		Services struct {
			Web struct {
				Image       string            `yaml:"image"`
				Ports       []string          `yaml:"ports"`
				Environment map[string]string `yaml:"environment"`
				XIncus      struct {
					Profiles []string `yaml:"profiles"`
				} `yaml:"x-incus"`
			} `yaml:"web"`
			DB struct {
				Image string `yaml:"image"`
			} `yaml:"db"`
		} `yaml:"services"`
	}
	require.NoError(t, yaml.Unmarshal(out, &parsed))
	require.Equal(t, "app", parsed.Name)
	require.Equal(t, "nginx:1.27", parsed.Services.Web.Image)
	require.Equal(t, []string{"9090:80"}, parsed.Services.Web.Ports)
	require.Equal(t, map[string]string{"A": "1", "B": "override", "C": "3"}, parsed.Services.Web.Environment)
	require.Equal(t, []string{"default"}, parsed.Services.Web.XIncus.Profiles)
	require.Equal(t, "postgres:15", parsed.Services.DB.Image)

	// Empty base or empty overlay returns the non-empty side cleanly.
	onlyBase, err := config.MergeYAML(base, []byte("   \n"))
	require.NoError(t, err)
	require.Equal(t, base, onlyBase)

	onlyOverlay, err := config.MergeYAML([]byte(""), overlay)
	require.NoError(t, err)
	require.Equal(t, overlay, onlyOverlay)

	// Comment-only YAML documents leave the other document intact.
	commentOverlay, err := config.MergeYAML(base, []byte("# comment only\n"))
	require.NoError(t, err)
	require.Equal(t, base, commentOverlay)

	commentBase, err := config.MergeYAML([]byte("# comment only\n"), overlay)
	require.NoError(t, err)
	require.Equal(t, overlay, commentBase)

	// Replacing null with a mapping and a mapping with a scalar both work cleanly.
	typeSwap, err := config.MergeYAML(
		[]byte("networks:\n  app: null\nservices:\n  web:\n    build:\n      context: ./app\n"),
		[]byte("networks:\n  app:\n    driver: bridge\nservices:\n  web:\n    build: ./override\n"),
	)
	require.NoError(t, err)
	require.Contains(t, string(typeSwap), "driver: bridge")
	require.Contains(t, string(typeSwap), "build: ./override")

	// Invalid YAML and non-mapping root fail cleanly on either side.
	_, err = config.MergeYAML([]byte("services: [1, 2"), overlay)
	require.Error(t, err)
	_, err = config.MergeYAML(base, []byte("services: [1, 2"))
	require.Error(t, err)
	_, err = config.MergeYAML([]byte("- list-root\n"), overlay)
	require.Error(t, err)
	_, err = config.MergeYAML(base, []byte("- list-root\n"))
	require.Error(t, err)
}

func TestRewriteImage(t *testing.T) {
	rules := map[string]string{
		"docker.io":                   "harbor.example.com/dockerhub-proxy",
		"ghcr.io":                     "harbor.example.com/ghcr-proxy",
		"docker.io/penpotapp/backend": "ghcr.io/myorg/penpot-backend",
		"docker.io/penpot":            "wrong.example.com/should-not-match",
		"[2001:db8::1]:5000":          "mirror.internal/ipv6-reg",
		"registry.example.com:5000":   "mirror.internal/custom-port",
		"localhost":                   "should-never-apply",
		"127.0.0.1:5000":              "should-never-apply",
		"[::1]:5000":                  "should-never-apply",
	}

	tests := []struct {
		name  string
		image string
		want  string
	}{
		{
			name:  "docker hub official shorthand normalized",
			image: "postgres:15",
			want:  "harbor.example.com/dockerhub-proxy/library/postgres:15",
		},
		{
			name:  "docker hub org shorthand normalized",
			image: "penpotapp/frontend:2.5.4",
			want:  "harbor.example.com/dockerhub-proxy/penpotapp/frontend:2.5.4",
		},
		{
			name:  "longest prefix wins over docker.io and respects segment boundary",
			image: "penpotapp/backend:2.5.4",
			want:  "ghcr.io/myorg/penpot-backend:2.5.4",
		},
		{
			name:  "longest prefix with digest",
			image: "docker.io/penpotapp/backend@sha256:abcdef1234",
			want:  "ghcr.io/myorg/penpot-backend@sha256:abcdef1234",
		},
		{
			name:  "legacy index.docker.io official image",
			image: "index.docker.io/redis:7",
			want:  "harbor.example.com/dockerhub-proxy/library/redis:7",
		},
		{
			name:  "ghcr image rewritten",
			image: "ghcr.io/octocompose/tool:v1",
			want:  "harbor.example.com/ghcr-proxy/octocompose/tool:v1",
		},
		{
			name:  "custom port registry rewritten",
			image: "registry.example.com:5000/team/app:1.0",
			want:  "mirror.internal/custom-port/team/app:1.0",
		},
		{
			name:  "non-loopback bracketed IPv6 registry with port",
			image: "[2001:db8::1]:5000/org/app:v1",
			want:  "mirror.internal/ipv6-reg/org/app:v1",
		},
		{
			name:  "non-loopback bracketed IPv6 registry with digest",
			image: "[2001:db8::1]:5000/org/app@sha256:deadbeef",
			want:  "mirror.internal/ipv6-reg/org/app@sha256:deadbeef",
		},
		{
			name:  "localhost excluded",
			image: "localhost/my-app:dev",
			want:  "localhost/my-app:dev",
		},
		{
			name:  "localhost with port excluded",
			image: "localhost:5000/my-app:dev",
			want:  "localhost:5000/my-app:dev",
		},
		{
			name:  "127.0.0.1 loopback excluded",
			image: "127.0.0.1:5000/my-app:dev",
			want:  "127.0.0.1:5000/my-app:dev",
		},
		{
			name:  "IPv6 loopback excluded",
			image: "[::1]:5000/my-app:dev",
			want:  "[::1]:5000/my-app:dev",
		},
		{
			name:  "IPv6 loopback without port excluded",
			image: "[::1]/my-app:dev",
			want:  "[::1]/my-app:dev",
		},
		{
			name:  "docker hub official image without tag",
			image: "postgres",
			want:  "harbor.example.com/dockerhub-proxy/library/postgres",
		},
		{
			name:  "exact prefix match without tag",
			image: "docker.io/penpotapp/backend",
			want:  "ghcr.io/myorg/penpot-backend",
		},
		{
			name:  "uppercase localhost excluded",
			image: "LOCALHOST/my-app:dev",
			want:  "LOCALHOST/my-app:dev",
		},
		{
			name:  "127.0.0.2 IPv4 loopback range excluded",
			image: "127.0.0.2:5000/my-app:dev",
			want:  "127.0.0.2:5000/my-app:dev",
		},
		{
			name:  "unmatched registry kept untouched",
			image: "quay.io/coreos/etcd:v3.5",
			want:  "quay.io/coreos/etcd:v3.5",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, config.RewriteImage(tc.image, rules))
		})
	}

	require.Equal(t, "", config.RewriteImage("", rules))
	require.Equal(t, "postgres:15", config.RewriteImage("postgres:15", nil))
	require.Equal(t, "mirror.internal/library/postgres:15", config.RewriteImage("postgres:15", map[string]string{
		"":           "ignored",
		"docker.io/": "mirror.internal/",
	}))
}

func TestLoadDeploymentOctoctl(t *testing.T) {
	// Missing compose file returns empty Octoctl without error.
	empty, err := config.LoadDeploymentOctoctl(t.TempDir(), "")
	require.NoError(t, err)
	require.Equal(t, config.Octoctl{}, empty)

	// YAML base + operator overlay merges x-octocompose.octoctl.
	yamlDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(yamlDir, "compose.yaml"), []byte(`
name: demo
x-octocompose:
  octoctl:
    operator: incus
    age:
      recipients: ["age1base"]
      identities: ["~/base.key"]
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(yamlDir, "compose.podman.yaml"), []byte(`
x-octocompose:
  octoctl:
    age:
      recipients: ["age1overlay"]
`), 0o600))

	gotYAML, err := config.LoadDeploymentOctoctl(yamlDir, "podman")
	require.NoError(t, err)
	require.Equal(t, "incus", gotYAML.Operator)
	require.Equal(t, []string{"age1overlay"}, gotYAML.Age.Recipients)
	require.Equal(t, []string{"~/base.key"}, gotYAML.Age.Identities)

	// CUE compose.cue loads concrete x-octocompose.octoctl.
	cueDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cueDir, "compose.cue"), []byte(`
package deploy
"x-octocompose": octoctl: {
	operator: "podman"
	age: recipients: ["age1cue"]
}
`), 0o600))
	gotCUE, err := config.LoadDeploymentOctoctl(cueDir, "")
	require.NoError(t, err)
	require.Equal(t, "podman", gotCUE.Operator)
	require.Equal(t, []string{"age1cue"}, gotCUE.Age.Recipients)
}

func TestLoadYAMLInclude(t *testing.T) {
	t.Run("merges string, object path, list path, nested includes, and operator overlay in order", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "parts", "nested"), 0o750))

		require.NoError(t, os.WriteFile(filepath.Join(dir, "parts", "nested", "deep.yaml"), []byte(`
services:
  app:
    environment:
      ORDER: deep
      DEEP: "yes"
  metrics:
    image: prom/prometheus:v2
`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "parts", "base-inc.yaml"), []byte(`
include:
  - ./nested/deep.yaml
services:
  app:
    environment:
      ORDER: base-inc
      FROM_BASE_INC: "yes"
x-octocompose:
  octoctl:
    operator: incus
    age:
      recipients: ["age1included"]
`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "extra-a.yaml"), []byte(`
services:
  app:
    environment:
      ORDER: extra-a
      A: "1"
`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "extra-b.yaml"), []byte(`
services:
  app:
    environment:
      ORDER: extra-b
      B: "2"
`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(`
name: inc-demo
include:
  - ./parts/base-inc.yaml
  - path: ./extra-a.yaml
  - path:
      - ./extra-b.yaml
services:
  app:
    image: nginx:1.27
    environment:
      ORDER: main
`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "incus-extra.yaml"), []byte(`
services:
  app:
    environment:
      INCUS_INC: "yes"
      ORDER: incus-inc
`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.incus.yaml"), []byte(`
include:
  - ./incus-extra.yaml
services:
  app:
    environment:
      ORDER: overlay
`), 0o600))

		in, err := config.Discover(dir, "incus")
		require.NoError(t, err)
		data, err := config.LoadYAML(in.BaseFile, in.OverlayFile)
		require.NoError(t, err)
		require.NotContains(t, string(data), "include:")

		var parsed struct {
			Name     string `yaml:"name"`
			Services struct {
				App struct {
					Image       string            `yaml:"image"`
					Environment map[string]string `yaml:"environment"`
				} `yaml:"app"`
				Metrics struct {
					Image string `yaml:"image"`
				} `yaml:"metrics"`
			} `yaml:"services"`
		}
		require.NoError(t, yaml.Unmarshal(data, &parsed))
		require.Equal(t, "inc-demo", parsed.Name)
		require.Equal(t, "nginx:1.27", parsed.Services.App.Image)
		require.Equal(t, "prom/prometheus:v2", parsed.Services.Metrics.Image)
		require.Equal(t, map[string]string{
			"DEEP":          "yes",
			"FROM_BASE_INC": "yes",
			"A":             "1",
			"B":             "2",
			"INCUS_INC":     "yes",
			"ORDER":         "overlay",
		}, parsed.Services.App.Environment)

		// LoadDeploymentOctoctl picks up x-octocompose.octoctl from included files.
		oct, err := config.LoadDeploymentOctoctl(dir, "incus")
		require.NoError(t, err)
		require.Equal(t, "incus", oct.Operator)
		require.Equal(t, []string{"age1included"}, oct.Age.Recipients)
	})

	t.Run("rejects include cycle", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("include:\n  - ./a.yaml\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "a.yaml"), []byte("include:\n  - ./b.yaml\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "b.yaml"), []byte("include:\n  - ./a.yaml\n"), 0o600))

		in, err := config.Discover(dir, "")
		require.NoError(t, err)
		_, err = config.LoadYAML(in.BaseFile, in.OverlayFile)
		require.ErrorIs(t, err, config.ErrIncludeCycle)
	})

	t.Run("rejects missing included file", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("include:\n  - ./missing.yaml\n"), 0o600))

		in, err := config.Discover(dir, "")
		require.NoError(t, err)
		_, err = config.LoadYAML(in.BaseFile, in.OverlayFile)
		require.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("rejects parent traversal and symlink escapes outside cwd", func(t *testing.T) {
		parent := t.TempDir()
		dir := filepath.Join(parent, "app")
		require.NoError(t, os.MkdirAll(dir, 0o750))
		outside := filepath.Join(parent, "secret.yaml")
		require.NoError(t, os.WriteFile(outside, []byte("services:\n  x:\n    image: nginx\n"), 0o600))

		require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("include:\n  - ../secret.yaml\n"), 0o600))
		in, err := config.Discover(dir, "")
		require.NoError(t, err)
		_, err = config.LoadYAML(in.BaseFile, in.OverlayFile)
		require.ErrorIs(t, err, config.ErrInvalidInclude)

		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "escape.yaml")))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("include:\n  - ./escape.yaml\n"), 0o600))
		_, err = config.LoadYAML(in.BaseFile, in.OverlayFile)
		require.Error(t, err)
	})

	t.Run("rejects unsupported include object fields", func(t *testing.T) {
		for _, body := range []string{
			"include:\n  - path: ./a.yaml\n    env_file: ./.env\n",
			"include:\n  - path: ./a.yaml\n    project_directory: .\n",
			"include: ./a.yaml\n",
			"include:\n  - path: []\n",
			"include:\n",
		} {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "a.yaml"), []byte("services: {}\n"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(body), 0o600))
			in, err := config.Discover(dir, "")
			require.NoError(t, err)
			_, err = config.LoadYAML(in.BaseFile, in.OverlayFile)
			require.ErrorIs(t, err, config.ErrInvalidInclude)
		}
	})
}
