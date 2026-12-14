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

	"filippo.io/age"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/secrets"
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
	eng.RenderFunc = testRender

	// EnsureRendered renders when builds/<target>/ does not exist yet.
	composeFiles, err := eng.EnsureRendered(context.Background(), "default@incus")
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(cwd, "builds", "default@incus", "demo", "compose.yaml")}, composeFiles.Files())
	require.FileExists(t, composeFiles.ComposeFile)

	// Modify rendered file with a marker to prove EnsureRendered reuses it without re-rendering.
	require.NoError(t, os.WriteFile(composeFiles.ComposeFile, []byte("# cached\nname: demo\n"), 0o600))
	reused, err := eng.EnsureRendered(context.Background(), "default@incus")
	require.NoError(t, err)
	require.Equal(t, composeFiles.Files(), reused.Files())
	data, err := os.ReadFile(reused.ComposeFile)
	require.NoError(t, err)
	require.Contains(t, string(data), "# cached")

	// Render always overwrites with fresh rendered output.
	fresh, err := eng.Render(context.Background(), "default@incus")
	require.NoError(t, err)
	data, err = os.ReadFile(fresh.ComposeFile)
	require.NoError(t, err)
	require.NotContains(t, string(data), "# cached")
	require.Contains(t, string(data), "image: nginx:1.27")
}

func TestEnsureRenderedPrefersTheBuildDir(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte("name: demo\nservices:\n  web:\n    image: nginx:1.27\n"), 0o600))

	eng := octo.NewEngine(cwd, nil)
	eng.GlobalConfigPath = ""
	eng.RenderFunc = testRender
	eng.BuildDir = filepath.Join(cwd, "builds", "default@incus.new")
	require.NoError(t, os.MkdirAll(eng.BuildDir, 0o750))

	composeFiles, err := eng.EnsureRendered(context.Background(), "default@incus")
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(eng.BuildDir, "demo", "compose.yaml")}, composeFiles.Files())
	require.NoDirExists(t, filepath.Join(cwd, "builds", "default@incus"))
}

func TestEnsureRenderedReadsTheLiveBuildBesideTransientDirs(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte("name: demo\nservices:\n  web:\n    image: nginx:1.27\n"), 0o600))

	eng := octo.NewEngine(cwd, nil)
	eng.GlobalConfigPath = ""
	eng.RenderFunc = testRender

	live, err := eng.EnsureRendered(context.Background(), "default@incus")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(live.ComposeFile, []byte("# live\nname: demo\n"), 0o600))

	for _, dir := range []string{"default@incus.new", "default@incus.old"} {
		path := filepath.Join(cwd, "builds", dir, "demo", "compose.yaml")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte("# "+dir+"\nname: demo\n"), 0o600))
	}

	reused, err := eng.EnsureRendered(context.Background(), "default@incus")
	require.NoError(t, err)
	require.Equal(t, live.Files(), reused.Files())

	data, err := os.ReadFile(reused.ComposeFile)
	require.NoError(t, err)
	require.Contains(t, string(data), "# live")
}

func TestEnsureRenderedRerendersEnvSecrets(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	t.Setenv("OCTOCOMPOSE_AGE_KEY", id.String())
	t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte(`
name: demo
services:
  app:
    image: nginx:1.27
    environment:
      DB_PASSWORD: "${DB_PASSWORD}"
secrets:
  db_password:
    environment: "DB_PASSWORD"
    x-octocompose:
      generate: "urlsafe:32"
`), 0o600))

	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets"), 0o750))
	err = secrets.WriteEncryptedSecret(
		filepath.Join(cwd, "octocompose", "secrets", "db_password.age"),
		[]byte("managed-secret"),
		[]age.Recipient{id.Recipient()},
	)
	require.NoError(t, err)

	eng := octo.NewEngine(cwd, nil)
	eng.GlobalConfigPath = ""
	eng.RenderFunc = testRender
	var stderr bytes.Buffer
	eng.Err = &stderr

	composeFiles, err := eng.EnsureRendered(context.Background(), "default@incus")
	require.NoError(t, err)

	// The decrypted secret reaches the operator process env; the rendered
	// compose keeps the ${DB_PASSWORD} interpolation placeholder.
	var stdout bytes.Buffer
	eng.Out = &stdout
	err = eng.Exec(context.Background(), cwd, nil, "/bin/sh", "-c", `printf '%s' "$DB_PASSWORD"`)
	require.NoError(t, err)
	require.Equal(t, "managed-secret", stdout.String())
	data, err := os.ReadFile(composeFiles.ComposeFile)
	require.NoError(t, err)
	require.Contains(t, string(data), "${DB_PASSWORD}")
	require.NotContains(t, string(data), "managed-secret")

	// A cached build that still declares an environment: secret is not reused;
	// EnsureRendered re-renders so the secret is decrypted again.
	marked := "# cached\nname: demo\nsecrets:\n  db_password:\n    environment: \"DB_PASSWORD\"\n"
	require.NoError(t, os.WriteFile(composeFiles.ComposeFile, []byte(marked), 0o600))
	reused, err := eng.EnsureRendered(context.Background(), "default@incus")
	require.NoError(t, err)
	require.Equal(t, composeFiles.Files(), reused.Files())
	data, err = os.ReadFile(reused.ComposeFile)
	require.NoError(t, err)
	require.NotContains(t, string(data), "# cached")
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

func TestEngineExecWithEnvSecrets(t *testing.T) {
	cwd := t.TempDir()
	var stdout, stderr bytes.Buffer
	eng := octo.NewEngine(cwd, nil)
	eng.Out = &stdout
	eng.Err = &stderr

	t.Setenv("DB_PASSWORD", "user-set")

	eng.SetEnvSecrets(map[string]string{
		"DB_PASSWORD": "managed-secret",
		"API_TOKEN":   "token-value",
	})

	// A variable already set in the shell keeps the user's value and warns;
	// the remaining secret is injected into the operator process.
	require.Contains(t, stderr.String(), "DB_PASSWORD")
	require.NotContains(t, stderr.String(), "managed-secret")
	err := eng.Exec(context.Background(), cwd, nil, "/bin/sh", "-c", `printf '%s|%s' "$DB_PASSWORD" "$API_TOKEN"`)
	require.NoError(t, err)
	require.Equal(t, "user-set|token-value", stdout.String())

	// extraEnv still overrides everything, as before.
	stdout.Reset()
	err = eng.Exec(context.Background(), cwd, []string{"API_TOKEN=extra-wins"}, "/bin/sh", "-c", `printf '%s' "$API_TOKEN"`)
	require.NoError(t, err)
	require.Equal(t, "extra-wins", stdout.String())

	// Setting no secrets clears previous entries.
	eng.SetEnvSecrets(nil)
	stdout.Reset()
	err = eng.Exec(context.Background(), cwd, nil, "/bin/sh", "-c", `printf '%s' "${API_TOKEN:-unset}"`)
	require.NoError(t, err)
	require.Equal(t, "unset", stdout.String())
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

	// Options are shown as (a|b|c) before the default.
	out.Reset()
	eng.In = strings.NewReader("vaapi\n")
	val, err = eng.PromptLine("values.transcoding", "cpu", "cpu", "nvenc", "vaapi")
	require.NoError(t, err)
	require.Equal(t, "vaapi", val)
	require.Equal(t, `values.transcoding ("cpu"|"nvenc"|"vaapi") [cpu]: `, out.String())
}

func TestCloneLeavesTheParentUntouched(t *testing.T) {
	cwd := t.TempDir()
	eng := octo.NewEngine(cwd, []string{"up"})
	eng.CacheDir = filepath.Join(cwd, "cache")
	eng.SetEnvSecrets(map[string]string{"OCTO_TEST_CLONE_SECRET": "from-parent"})
	eng.RuntimeExtensions = []string{"forge"}
	eng.BuildDir = filepath.Join(cwd, "live")

	parentHookRan := false
	eng.AddBefore(octo.ClassDeploy, func(_ context.Context, _ octo.Class, _ string, _ string, _ error) error {
		parentHookRan = true
		return nil
	})

	clone := eng.Clone(cwd, []string{"up", "-d"})
	require.Equal(t, cwd, clone.Cwd)
	require.Equal(t, []string{"up", "-d"}, clone.Args)
	require.Equal(t, eng.CacheDir, clone.CacheDir)
	require.Same(t, eng.In, clone.In)
	require.Same(t, eng.Out, clone.Out)
	require.Same(t, eng.Err, clone.Err)

	var cloneHookRan bool
	clone.RuntimeExtensions[0] = "beta"
	clone.BuildDir = filepath.Join(cwd, "staging")
	clone.AddBefore(octo.ClassDeploy, func(_ context.Context, _ octo.Class, _ string, _ string, _ error) error {
		cloneHookRan = true
		return nil
	})
	require.Equal(t, []string{"forge"}, eng.RuntimeExtensions)
	require.Equal(t, filepath.Join(cwd, "live"), eng.BuildDir)
	require.NoError(t, clone.Before(context.Background(), octo.ClassDeploy, "default@incus", "up"))
	require.True(t, cloneHookRan)
	require.False(t, parentHookRan)

	// The parent's decrypted secrets reach a subprocess; the clone starts empty.
	var parentOut bytes.Buffer
	eng.Out = &parentOut
	err := eng.Exec(context.Background(), cwd, nil, "sh", "-c", `printf %s "$OCTO_TEST_CLONE_SECRET"`)
	require.NoError(t, err)
	require.Equal(t, "from-parent", parentOut.String())

	var cloneOut bytes.Buffer
	clone.Out = &cloneOut
	err = clone.Exec(context.Background(), cwd, nil, "sh", "-c", `printf %s "$OCTO_TEST_CLONE_SECRET"`)
	require.NoError(t, err)
	require.Empty(t, cloneOut.String())
}

// testRender wires render.Build as the engine's render step, mirroring cmd.
func testRender(ctx context.Context, opts octo.RenderOptions) (octo.RenderResult, error) {
	res, err := render.Build(ctx, render.Options{
		Cwd:              opts.Cwd,
		Target:           opts.Target,
		GlobalConfigPath: opts.GlobalConfigPath,
		CacheDir:         opts.CacheDir,
		BuildDir:         opts.BuildDir,
	})
	if err != nil {
		return octo.RenderResult{}, err
	}
	return octo.RenderResult{ComposeFile: res.ComposeFile, Overlays: res.Overlays, EnvSecrets: res.EnvSecrets}, nil
}

func TestTargets(t *testing.T) {
	cwd := t.TempDir()
	for _, dir := range []string{"staging@docker", "prod@incus", "malformed", "no-operator@"} {
		require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "targets", dir), 0o750))
	}
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "targets", "loose-file"), []byte("x"), 0o600))

	targets, err := octo.Targets(cwd)
	require.NoError(t, err)
	require.Equal(t, []string{"prod@incus", "staging@docker"}, targets)

	// A missing layout yields no targets, not an error.
	targets, err = octo.Targets(t.TempDir())
	require.NoError(t, err)
	require.Empty(t, targets)

	targets, err = octo.Targets("")
	require.NoError(t, err)
	require.Empty(t, targets)
}
