package octo_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
)

func TestEngineHooksOrderAndAbort(t *testing.T) {
	eng := octo.NewEngine(t.TempDir(), nil)

	var trace []string
	eng.AddBefore(octo.ClassDeploy, func(_ context.Context, _ octo.Class, target string, cmd string, _ error) error {
		trace = append(trace, "before1:"+target+":"+cmd)
		return nil
	})
	eng.AddBefore(octo.ClassDeploy, func(_ context.Context, _ octo.Class, _ string, _ string, _ error) error {
		trace = append(trace, "before2")
		return nil
	})

	errAfter := errors.New("after-err")
	eng.AddAfter(octo.ClassDeploy, func(_ context.Context, _ octo.Class, _ string, _ string, err error) error {
		trace = append(trace, "after1:"+err.Error())
		return err
	})
	eng.AddAfter(octo.ClassDeploy, func(_ context.Context, _ octo.Class, _ string, _ string, err error) error {
		trace = append(trace, "after2:"+err.Error())
		return errAfter
	})

	require.NoError(t, eng.Before(context.Background(), octo.ClassDeploy, "default@incus", "up"))
	gotErr := eng.After(context.Background(), octo.ClassDeploy, "default@incus", "up", errors.New("run-err"))
	require.ErrorIs(t, gotErr, errAfter)
	require.Equal(t, []string{
		"before1:default@incus:up",
		"before2",
		"after2:run-err",
		"after1:after-err",
	}, trace)

	// Failing first Before hook aborts chain before second hook runs.
	engAbort := octo.NewEngine(t.TempDir(), nil)
	sentinel := errors.New("preflight-failed")
	secondRan := false
	engAbort.AddBefore(octo.ClassDeploy, func(_ context.Context, _ octo.Class, _ string, _ string, _ error) error {
		return sentinel
	})
	engAbort.AddBefore(octo.ClassDeploy, func(_ context.Context, _ octo.Class, _ string, _ string, _ error) error {
		secondRan = true
		return nil
	})
	require.ErrorIs(t, engAbort.Before(context.Background(), octo.ClassDeploy, "default@incus", "up"), sentinel)
	require.False(t, secondRan)

	// Nil engine hooks are no-ops.
	var nilEng *octo.Engine
	require.NoError(t, nilEng.Before(context.Background(), octo.ClassDeploy, "", "up"))
	require.ErrorIs(t, nilEng.After(context.Background(), octo.ClassDeploy, "", "up", sentinel), sentinel)
}

func TestTargetDirAndVars(t *testing.T) {
	cwd := t.TempDir()
	eng := octo.NewEngine(cwd, nil)

	require.Empty(t, eng.TargetDir(""))
	targetDir := eng.TargetDir("prod@incus")
	require.Equal(t, filepath.Join(cwd, "octocompose", "targets", "prod@incus"), targetDir)

	// Missing var returns empty string without error.
	val, err := octo.ReadVar(targetDir, "remote")
	require.NoError(t, err)
	require.Empty(t, val)

	val, err = octo.ReadVar("", "remote")
	require.NoError(t, err)
	require.Empty(t, val)

	// WriteVar trims and writes atomically with trailing newline.
	require.NoError(t, octo.WriteVar(targetDir, "remote", "  prod-host  "))
	val, err = octo.ReadVar(targetDir, "remote")
	require.NoError(t, err)
	require.Equal(t, "prod-host", val)

	// Overwrite updates existing var cleanly.
	require.NoError(t, octo.WriteVar(targetDir, "remote", "prod-host-2"))
	val, err = octo.ReadVar(targetDir, "remote")
	require.NoError(t, err)
	require.Equal(t, "prod-host-2", val)

	require.Error(t, octo.WriteVar("", "remote", "x"))
}

func TestEngineRenderAndEnsureRendered(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte(`
name: demo
services:
  web:
    image: nginx:1.27
`), 0o600))

	eng := octo.NewEngine(cwd, nil)
	eng.GlobalConfigPath = ""

	// EnsureRendered renders when builds/<target>/ does not exist yet.
	composePath, err := eng.EnsureRendered(context.Background(), "default@incus")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(cwd, "builds", "default@incus", "demo", "compose.yaml"), composePath)
	require.FileExists(t, composePath)

	// Modify rendered file with a marker to prove EnsureRendered reuses it without re-rendering.
	require.NoError(t, os.WriteFile(composePath, []byte("# cached\nname: demo\n"), 0o600))
	reused, err := eng.EnsureRendered(context.Background(), "default@incus")
	require.NoError(t, err)
	require.Equal(t, composePath, reused)
	data, err := os.ReadFile(reused)
	require.NoError(t, err)
	require.Contains(t, string(data), "# cached")

	// Render always overwrites with fresh rendered output.
	fresh, err := eng.Render(context.Background(), "default@incus")
	require.NoError(t, err)
	data, err = os.ReadFile(fresh)
	require.NoError(t, err)
	require.NotContains(t, string(data), "# cached")
	require.Contains(t, string(data), "image: nginx:1.27")
}

func TestEngineExecAndExecOutput(t *testing.T) {
	cwd := t.TempDir()
	var stdout, stderr bytes.Buffer
	eng := octo.NewEngine(cwd, nil)
	eng.In = strings.NewReader("hello-stdin")
	eng.Out = &stdout
	eng.Err = &stderr

	t.Setenv("OCTO_TEST_VAR", "from-parent")
	err := eng.Exec(context.Background(), cwd, []string{"OCTO_TEST_VAR=overridden"}, "/bin/sh", "-c", `printf '%s:%s' "$OCTO_TEST_VAR" "$(cat)"`)
	require.NoError(t, err)
	require.Equal(t, "overridden:hello-stdin", stdout.String())

	// Non-zero exit code is preserved as *exec.ExitError.
	err = eng.Exec(context.Background(), cwd, nil, "/bin/sh", "-c", "exit 42")
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, 42, exitErr.ExitCode())

	out, err := octo.ExecOutput(context.Background(), cwd, []string{"PROBE_ENV=ok"}, "/bin/sh", "-c", `printf '%s' "$PROBE_ENV"`)
	require.NoError(t, err)
	require.Equal(t, "ok", string(out))
}

func TestProjectExistsInJSON(t *testing.T) {
	t.Run("JSON array match and miss", func(t *testing.T) {
		data := []byte(`[{"Name":"alpha","Status":"running(1)"},{"Name":"beta","Status":"exited(1)"}]`)
		ok, err := octo.ProjectExistsInJSON(data, "beta")
		require.NoError(t, err)
		require.True(t, ok)

		ok, err = octo.ProjectExistsInJSON(data, "gamma")
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("NDJSON stream match and miss", func(t *testing.T) {
		data := []byte("{\"Name\":\"alpha\"}\n{\"name\":\"my-penpot\"}\n")
		ok, err := octo.ProjectExistsInJSON(data, "my-penpot")
		require.NoError(t, err)
		require.True(t, ok)

		ok, err = octo.ProjectExistsInJSON(data, "other")
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("empty output returns false", func(t *testing.T) {
		ok, err := octo.ProjectExistsInJSON([]byte("   \n"), "alpha")
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("invalid JSON returns error", func(t *testing.T) {
		_, err := octo.ProjectExistsInJSON([]byte("[invalid"), "alpha")
		require.Error(t, err)

		_, err = octo.ProjectExistsInJSON([]byte("{invalid"), "alpha")
		require.Error(t, err)
	})
}

func TestHasLocalFiles(t *testing.T) {
	t.Run("pure image and named volume has no local files", func(t *testing.T) {
		dir := t.TempDir()
		compose := filepath.Join(dir, "compose.yaml")
		require.NoError(t, os.WriteFile(compose, []byte(`
name: clean
services:
  app:
    image: nginx:1.27
    volumes:
      - data:/var/data
      - type: volume
        source: data
        target: /var/other
volumes:
  data: {}
`), 0o600))

		has, err := octo.HasLocalFiles(compose)
		require.NoError(t, err)
		require.False(t, has)
	})

	t.Run("detects secrets dir in build dir", func(t *testing.T) {
		dir := t.TempDir()
		compose := filepath.Join(dir, "compose.yaml")
		require.NoError(t, os.WriteFile(compose, []byte("name: s\nservices:\n  app:\n    image: nginx\n"), 0o600))
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "secrets"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "secrets", "db"), []byte("pw"), 0o600))

		has, err := octo.HasLocalFiles(compose)
		require.NoError(t, err)
		require.True(t, has)
	})

	t.Run("detects short bind mount", func(t *testing.T) {
		dir := t.TempDir()
		compose := filepath.Join(dir, "compose.yaml")
		require.NoError(t, os.WriteFile(compose, []byte(`
services:
  app:
    image: nginx
    volumes:
      - /tmp/host:/container
`), 0o600))

		has, err := octo.HasLocalFiles(compose)
		require.NoError(t, err)
		require.True(t, has)
	})

	t.Run("detects long bind mount", func(t *testing.T) {
		dir := t.TempDir()
		compose := filepath.Join(dir, "compose.yaml")
		require.NoError(t, os.WriteFile(compose, []byte(`
services:
  app:
    image: nginx
    volumes:
      - type: bind
        source: /tmp/host
        target: /container
`), 0o600))

		has, err := octo.HasLocalFiles(compose)
		require.NoError(t, err)
		require.True(t, has)
	})

	t.Run("detects configs file entry", func(t *testing.T) {
		dir := t.TempDir()
		compose := filepath.Join(dir, "compose.yaml")
		require.NoError(t, os.WriteFile(compose, []byte(`
services:
  app:
    image: nginx
configs:
  cfg:
    file: /etc/app.toml
`), 0o600))

		has, err := octo.HasLocalFiles(compose)
		require.NoError(t, err)
		require.True(t, has)
	})
}

func TestClassifyArgs(t *testing.T) {
	overrides := map[string]octo.Class{
		"healthd": octo.ClassDirect,
		"backup":  octo.ClassRuntime,
	}

	tests := []struct {
		name      string
		args      []string
		wantCmd   string
		wantClass octo.Class
	}{
		{"empty args", nil, "", octo.ClassHelp},
		{"top-level --help", []string{"--help"}, "help", octo.ClassHelp},
		{"top-level -h", []string{"-h"}, "help", octo.ClassHelp},
		{"help subcommand", []string{"help"}, "help", octo.ClassHelp},
		{"top-level --version", []string{"--version"}, "version", octo.ClassVersion},
		{"version subcommand", []string{"version"}, "version", octo.ClassVersion},
		{"ls direct", []string{"ls", "--all"}, "ls", octo.ClassDirect},
		{"up deploy", []string{"up", "-d"}, "up", octo.ClassDeploy},
		{"unknown engine value flag before up", []string{"--remote", "prod", "--future-flag", "val", "--profile=debug", "up", "-d"}, "up", octo.ClassDeploy},
		{"subcommand --help becomes direct", []string{"up", "--help"}, "up", octo.ClassDirect},
		{"help after double dash stays render", []string{"run", "--rm", "--", "bash", "--help"}, "run", octo.ClassRender},
		{"run before ls stops at run", []string{"run", "--rm", "web", "ls"}, "run", octo.ClassRender},
		{"config render", []string{"config"}, "config", octo.ClassRender},
		{"push render", []string{"push"}, "push", octo.ClassRender},
		{"restart runtime", []string{"restart", "web"}, "restart", octo.ClassRuntime},
		{"down runtime", []string{"down"}, "down", octo.ClassRuntime},
		{"unknown subcommand defaults to runtime", []string{"custom-sub"}, "custom-sub", octo.ClassRuntime},
		{"engine override direct", []string{"healthd", "status"}, "healthd", octo.ClassDirect},
		{"engine override runtime", []string{"backup", "list"}, "backup", octo.ClassRuntime},
		{"only flags falls back to help", []string{"--debug"}, "", octo.ClassHelp},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd, class := octo.ClassifyArgs(tc.args, overrides)
			require.Equal(t, tc.wantCmd, cmd)
			require.Equal(t, tc.wantClass, class)
		})
	}
}

func TestPromptLine(t *testing.T) {
	var out bytes.Buffer
	eng := octo.NewEngine(t.TempDir(), nil)
	eng.Out = &out
	eng.In = strings.NewReader("  prod-host \n")

	val, err := eng.PromptLine("Incus remote", "local")
	require.NoError(t, err)
	require.Equal(t, "prod-host", val)
	require.Equal(t, "Incus remote [local]: ", out.String())

	// Blank line returns default.
	out.Reset()
	eng.In = strings.NewReader("\n")
	val, err = eng.PromptLine("Incus remote", "local")
	require.NoError(t, err)
	require.Equal(t, "local", val)
}
