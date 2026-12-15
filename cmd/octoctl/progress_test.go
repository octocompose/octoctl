package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/octocompose/octo/progress"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/operator"
)

func TestProgressFlagForwardingAndModes(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("OCTOCOMPOSE_PROGRESS", "")
	t.Setenv("INCUS_COMPOSE_PROGRESS", "")
	t.Setenv("COMPOSE_PROGRESS", "")
	t.Setenv("INCUS_REMOTE", "")

	t.Run("docker/incus eat *_PROGRESS and always pass --progress=json; podman forwards --progress", func(t *testing.T) {
		cwd := t.TempDir()
		binDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte(`
name: demo
services:
  web:
    image: nginx:1.27
`), 0o600))

		writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
echo "engine-args:$*"
printf '{"id":"Container web","status":"Done","text":"Started"}\n' >&2
`)
		writeFakeBin(t, binDir, "podman", `
if [ "$1" = "compose" ] && [ "$2" = "ls" ]; then echo '[]'; exit 0; fi
echo "podman-args:$*"
`)
		t.Setenv("PATH", binDir)

		// COMPOSE_PROGRESS=plain is eaten by octoctl; incus-compose gets --progress=json.
		t.Setenv("COMPOSE_PROGRESS", "plain")
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, []string{"-t", "prod@incus", "up", "-d"})
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		require.NoError(t, run(context.Background(), eng))
		require.Contains(t, out.String(), "--progress=json up -d")
		require.Equal(t, "Container web Started\n", errBuf.String())

		// INCUS_COMPOSE_PROGRESS=json overrides COMPOSE_PROGRESS.
		t.Setenv("INCUS_COMPOSE_PROGRESS", "json")
		out.Reset()
		errBuf.Reset()
		eng = octo.NewEngine(cwd, []string{"-t", "prod@incus", "up", "-d"})
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		require.NoError(t, run(context.Background(), eng))
		require.Contains(t, out.String(), "--progress=json up -d")
		var rec map[string]any
		require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(errBuf.String())), &rec))
		require.Equal(t, "Container web", rec["id"])
		require.Equal(t, "Done", rec["status"])

		// Podman still receives --progress plain verbatim.
		out.Reset()
		errBuf.Reset()
		eng = octo.NewEngine(cwd, []string{"--progress", "plain", "-t", "prod@podman", "up", "-d"})
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		require.NoError(t, run(context.Background(), eng))
		require.Contains(t, out.String(), "--progress plain up -d")
	})

	t.Run("octo verify --dir emits plain and json progress on stderr and rejects unknown mode", func(t *testing.T) {
		repoDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(repoDir, "cue.mod"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, "cue.mod", "module.cue"),
			[]byte("module: \"example.com/progtest\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
		chartDir := filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r1")
		require.NoError(t, os.MkdirAll(chartDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"), []byte(`package demo
meta: name: "demo"
services: web: image: "docker.io/library/nginx:1.27"
`), 0o600))

		runArgs := func(args ...string) (string, string, error) {
			var out, errBuf bytes.Buffer
			eng := octo.NewEngine(repoDir, args)
			eng.GlobalConfigPath = ""
			eng.Out = &out
			eng.Err = &errBuf
			err := run(context.Background(), eng)
			return out.String(), errBuf.String(), err
		}

		// Plain via leading flag.
		out, errOut, err := runArgs("--progress=plain", "octo", "verify", "--dir", repoDir)
		require.NoError(t, err)
		require.Contains(t, out, "module vets clean")
		require.Contains(t, errOut, "module Vetting CUE module")
		require.Contains(t, errOut, "module Clean")

		// JSON via subcommand flag.
		_, errOut, err = runArgs("octo", "verify", "--progress", "json", "--dir", repoDir)
		require.NoError(t, err)
		lines := strings.Split(strings.TrimSpace(errOut), "\n")
		require.NotEmpty(t, lines)
		for _, line := range lines {
			var rec map[string]any
			require.NoError(t, json.Unmarshal([]byte(line), &rec))
			require.NotEmpty(t, rec["id"])
			require.NotEmpty(t, rec["status"])
		}

		// Quiet stays silent on stderr.
		_, errOut, err = runArgs("octo", "verify", "--progress", "quiet", "--dir", repoDir)
		require.NoError(t, err)
		require.Empty(t, errOut)

		// Invalid mode fails clearly.
		_, _, err = runArgs("octo", "verify", "--progress", "bogus", "--dir", repoDir)
		require.Error(t, err)
		require.Contains(t, err.Error(), "unknown --progress mode")
	})

	t.Run("docker and incus stream --progress=json into octo/progress", func(t *testing.T) {
		require.True(t, octo.SupportsJSONProgress([]string{"up", "-d"}))
		require.True(t, octo.SupportsJSONProgress([]string{"down"}))
		require.False(t, octo.SupportsJSONProgress([]string{"up"}))
		require.False(t, octo.SupportsJSONProgress([]string{"exec", "web", "sh"}))
		require.False(t, octo.SupportsJSONProgress([]string{"--progress=plain", "up", "-d"}))

		cwd := t.TempDir()
		binDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte(`
name: stream-demo
services:
  web:
    image: nginx:1.27
`), 0o600))

		writeFakeBin(t, binDir, "docker", `
if [ "$1" = "compose" ] && [ "$2" = "ls" ]; then echo '[]'; exit 0; fi
echo "argv:$*"
printf '{"id":"Container web","status":"Working","text":"Starting"}\n' >&2
printf '{"id":"Container web","status":"Done","text":"Started"}\n' >&2
printf 'raw engine warning\n' >&2
`)
		t.Setenv("PATH", binDir)

		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, []string{"up", "-d"})
		eng.GlobalConfigPath = ""
		eng.RenderFunc = engineRender
		eng.Out = &out
		eng.Err = &errBuf
		eng.Progress = progress.Plain(&errBuf)
		eng.StreamProgress = true
		eng.ProgressParent = "step-1"

		op, err := operator.NewOperator("docker", eng)
		require.NoError(t, err)
		require.NoError(t, op.Run(context.Background(), "default@docker"))

		require.Contains(t, out.String(), "--progress=json up -d")
		require.Equal(t, "Container web Starting\nContainer web Started\nraw engine warning\n", errBuf.String())
	})
}
