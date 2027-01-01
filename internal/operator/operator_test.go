package operator_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/operator"
	"github.com/octocompose/octoctl/internal/render"
)

// testRender wires render.Build as the engine's render step, mirroring cmd.
func testRender(ctx context.Context, opts octo.RenderOptions) (octo.RenderResult, error) {
	res, err := render.Build(ctx, render.Options{
		Cwd:              opts.Cwd,
		Target:           opts.Target,
		GlobalConfigPath: opts.GlobalConfigPath,
		CacheDir:         opts.CacheDir,
	})
	if err != nil {
		return octo.RenderResult{}, err
	}

	steps := make([]octo.Step, 0, len(res.Phases))
	for _, phase := range res.Phases {
		steps = append(steps, octo.Step{Phase: phase.Phase, Address: phase.Address, Service: phase.Service})
	}

	return octo.RenderResult{
		Project:     res.Project,
		ComposeFile: res.ComposeFile,
		Overlays:    res.Overlays,
		EnvSecrets:  res.EnvSecrets,
		BuildDir:    res.BuildDir,
		Steps:       steps,
	}, nil
}

func writeFakeBin(t *testing.T, dir string, name string, script string) {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o700))
}

func writeCompose(t *testing.T, dir string, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(content), 0o600))
}

func TestAllAndNewOperator(t *testing.T) {
	eng := octo.NewEngine(t.TempDir(), nil)
	eng.RenderFunc = testRender
	all := operator.All(eng)
	require.Len(t, all, 3)
	require.Equal(t, []string{"incus", "podman", "docker"}, []string{
		all[0].Name(), all[1].Name(), all[2].Name(),
	})

	for _, name := range []string{"incus", "podman", "docker"} {
		op, err := operator.NewOperator(name, eng)
		require.NoError(t, err)
		require.Equal(t, name, op.Name())
	}

	_, err := operator.NewOperator("kubernetes", eng)
	require.ErrorIs(t, err, octo.ErrUnknownOperator)
}

func TestResolveFiveSteps(t *testing.T) {
	t.Run("step 1 explicit target@op, operator flag, conflict, and unknown", func(t *testing.T) {
		cwd := t.TempDir()
		eng := octo.NewEngine(cwd, nil)
		eng.RenderFunc = testRender
		ops := operator.All(eng)

		target, op, err := octo.Resolve(context.Background(), cwd, ops, octo.ResolveOptions{
			TargetArg: "prod@docker",
		})
		require.NoError(t, err)
		require.Equal(t, "prod@docker", target)
		require.Equal(t, "docker", op.Name())

		target, op, err = octo.Resolve(context.Background(), cwd, ops, octo.ResolveOptions{
			OperatorArg: "podman",
		})
		require.NoError(t, err)
		require.Equal(t, "default@podman", target)
		require.Equal(t, "podman", op.Name())

		_, _, err = octo.Resolve(context.Background(), cwd, ops, octo.ResolveOptions{
			TargetArg:   "prod@incus",
			OperatorArg: "docker",
		})
		require.ErrorIs(t, err, octo.ErrConflictingOperator)

		_, _, err = octo.Resolve(context.Background(), cwd, ops, octo.ResolveOptions{
			TargetArg: "prod@k8s",
		})
		require.ErrorIs(t, err, octo.ErrUnknownOperator)

		_, _, err = octo.Resolve(context.Background(), cwd, ops, octo.ResolveOptions{
			TargetArg: "@incus",
		})
		require.Error(t, err)
	})

	t.Run("step 2 single target dir match and ambiguity guards", func(t *testing.T) {
		cwd := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "targets", "default@podman"), 0o750))
		eng := octo.NewEngine(cwd, nil)
		eng.RenderFunc = testRender
		ops := operator.All(eng)

		target, op, err := octo.Resolve(context.Background(), cwd, ops, octo.ResolveOptions{})
		require.NoError(t, err)
		require.Equal(t, "default@podman", target)
		require.Equal(t, "podman", op.Name())

		// Adding a second default@* dir triggers ErrAmbiguousTarget.
		require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "targets", "default@docker"), 0o750))
		_, _, err = octo.Resolve(context.Background(), cwd, ops, octo.ResolveOptions{})
		require.ErrorIs(t, err, octo.ErrAmbiguousTarget)

		// Missing default@* while named targets exist triggers ErrAmbiguousTarget unless Projectless.
		cwdMulti := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(cwdMulti, "octocompose", "targets", "prod@docker"), 0o750))
		require.NoError(t, os.MkdirAll(filepath.Join(cwdMulti, "octocompose", "targets", "staging@incus"), 0o750))

		binDir := t.TempDir()
		writeFakeBin(t, binDir, "incus-compose", `exit 0`)
		t.Setenv("PATH", binDir)

		engMulti := octo.NewEngine(cwdMulti, nil)
		eng.RenderFunc = testRender
		opsMulti := operator.All(engMulti)

		_, _, err = octo.Resolve(context.Background(), cwdMulti, opsMulti, octo.ResolveOptions{})
		require.ErrorIs(t, err, octo.ErrAmbiguousTarget)

		target, op, err = octo.Resolve(context.Background(), cwdMulti, opsMulti, octo.ResolveOptions{
			Projectless: true,
		})
		require.NoError(t, err)
		require.Equal(t, "staging@incus", target)
		require.Equal(t, "incus", op.Name())
	})

	t.Run("step 3 configured operator", func(t *testing.T) {
		cwd := t.TempDir()
		eng := octo.NewEngine(cwd, nil)
		eng.RenderFunc = testRender

		target, op, err := octo.Resolve(context.Background(), cwd, operator.All(eng), octo.ResolveOptions{
			ConfiguredOp: "podman",
		})
		require.NoError(t, err)
		require.Equal(t, "default@podman", target)
		require.Equal(t, "podman", op.Name())
	})

	t.Run("step 4 parallel Exists probe picks single match or errors on multiple", func(t *testing.T) {
		cwd := t.TempDir()
		binDir := t.TempDir()
		writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
echo '[]'
`)
		writeFakeBin(t, binDir, "docker", `
if [ "$1" = "compose" ] && [ "$2" = "ls" ]; then
  echo '[{"Name":"my-penpot","Status":"running(3)"}]'
  exit 0
fi
exit 0
`)
		t.Setenv("PATH", binDir)

		eng := octo.NewEngine(cwd, nil)
		eng.RenderFunc = testRender
		target, op, err := octo.Resolve(context.Background(), cwd, operator.All(eng), octo.ResolveOptions{
			ProjectHint: "my-penpot",
		})
		require.NoError(t, err)
		require.Equal(t, "default@docker", target)
		require.Equal(t, "docker", op.Name())

		// Both incus and docker report the project -> ErrAmbiguousEngine.
		writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
echo '[{"Name":"my-penpot"}]'
`)
		_, _, err = octo.Resolve(context.Background(), cwd, operator.All(eng), octo.ResolveOptions{
			ProjectHint: "my-penpot",
		})
		require.ErrorIs(t, err, octo.ErrAmbiguousEngine)
	})

	t.Run("step 5 fresh ranking fallback incus -> podman -> docker and ErrNoOperator", func(t *testing.T) {
		cwd := t.TempDir()
		binDir := t.TempDir()
		writeFakeBin(t, binDir, "podman", `exit 0`)
		writeFakeBin(t, binDir, "docker", `exit 0`)
		t.Setenv("PATH", binDir)
		t.Setenv("CONTAINER_CONNECTION", "")
		t.Setenv("CONTAINER_HOST", "")

		eng := octo.NewEngine(cwd, nil)
		eng.RenderFunc = testRender
		target, op, err := octo.Resolve(context.Background(), cwd, operator.All(eng), octo.ResolveOptions{})
		require.NoError(t, err)
		require.Equal(t, "default@podman", target)
		require.Equal(t, "podman", op.Name())

		// Empty PATH -> ErrNoOperator.
		t.Setenv("PATH", t.TempDir())
		_, _, err = octo.Resolve(context.Background(), cwd, operator.All(eng), octo.ResolveOptions{})
		require.ErrorIs(t, err, octo.ErrNoOperator)
	})
}

func TestIncusOperatorLifecycle(t *testing.T) {
	cwd := t.TempDir()
	binDir := t.TempDir()
	argLog := filepath.Join(cwd, "args.log")

	writeCompose(t, cwd, `
name: incus-app
services:
  web:
    image: nginx:1.27
`)
	writeFakeBin(t, binDir, "incus-compose", `
printf 'REMOTE=%s ARGS=%s\n' "${INCUS_REMOTE:-}" "$*" >> "`+argLog+`"
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then
  echo '[{"Name":"incus-app"}]'
fi
`)
	t.Setenv("PATH", binDir)
	t.Setenv("INCUS_REMOTE", "")

	eng := octo.NewEngine(cwd, []string{"up", "-d"})
	eng.RenderFunc = testRender
	eng.GlobalConfigPath = ""
	var out bytes.Buffer
	eng.Out = &out
	eng.In = strings.NewReader("prod-remote\n")

	op, err := operator.NewOperator("incus", eng)
	require.NoError(t, err)
	require.True(t, op.Available(context.Background()))

	// Init persists remote var under targets/prod@incus/remote.
	require.NoError(t, op.Init(context.Background(), "prod@incus"))
	saved, err := octo.ReadVar(eng.TargetDir("prod@incus"), "remote")
	require.NoError(t, err)
	require.Equal(t, "prod-remote", saved)

	exists, err := op.Exists(context.Background(), "incus-app", "prod@incus")
	require.NoError(t, err)
	require.True(t, exists)

	// Run up renders compose.yaml, passes -f <compose> and INCUS_REMOTE=prod-remote.
	require.NoError(t, op.Run(context.Background(), "prod@incus"))

	// Env var INCUS_REMOTE overrides saved target var file; healthd gets the last build.
	t.Setenv("INCUS_REMOTE", "env-remote")
	eng.Args = []string{"healthd", "status"}
	require.NoError(t, op.Run(context.Background(), "prod@incus"))

	logBytes, err := os.ReadFile(argLog)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	require.GreaterOrEqual(t, len(lines), 3)
	require.Contains(t, lines[len(lines)-2], "REMOTE=prod-remote ARGS=-f "+filepath.Join(cwd, "builds", "prod@incus", "incus-app", "compose.yaml")+" --os-env up -d")
	require.Contains(t, lines[len(lines)-1], "REMOTE=env-remote ARGS=-f "+filepath.Join(cwd, "builds", "prod@incus", "incus-app", "compose.yaml")+" --os-env healthd status")
}

func TestContextName(t *testing.T) {
	ctx := context.Background()

	t.Run("incus remote var", func(t *testing.T) {
		cwd := t.TempDir()
		eng := octo.NewEngine(cwd, nil)
		op, err := operator.NewOperator("incus", eng)
		require.NoError(t, err)

		t.Setenv("INCUS_REMOTE", "")
		require.NoError(t, octo.WriteVar(eng.TargetDir("default@incus"), "remote", "pve01"))
		name, err := op.ContextName(ctx, "default@incus")
		require.NoError(t, err)
		assert.Equal(t, "pve01", name)

		t.Setenv("INCUS_REMOTE", "env-remote")
		name, err = op.ContextName(ctx, "default@incus")
		require.NoError(t, err)
		assert.Equal(t, "env-remote", name)
	})

	t.Run("docker context var", func(t *testing.T) {
		cwd := t.TempDir()
		eng := octo.NewEngine(cwd, nil)
		op, err := operator.NewOperator("docker", eng)
		require.NoError(t, err)

		require.NoError(t, octo.WriteVar(eng.TargetDir("default@docker"), "context", "remote-ctx"))
		name, err := op.ContextName(ctx, "default@docker")
		require.NoError(t, err)
		assert.Equal(t, "remote-ctx", name)

		t.Setenv("DOCKER_CONTEXT", "env-ctx")
		name, err = op.ContextName(ctx, "default@docker")
		require.NoError(t, err)
		assert.Equal(t, "env-ctx", name)
	})

	t.Run("podman connection var", func(t *testing.T) {
		cwd := t.TempDir()
		eng := octo.NewEngine(cwd, nil)
		op, err := operator.NewOperator("podman", eng)
		require.NoError(t, err)

		require.NoError(t, octo.WriteVar(eng.TargetDir("default@podman"), "connection", "remote-conn"))
		name, err := op.ContextName(ctx, "default@podman")
		require.NoError(t, err)
		assert.Equal(t, "remote-conn", name)

		t.Setenv("CONTAINER_CONNECTION", "env-conn")
		name, err = op.ContextName(ctx, "default@podman")
		require.NoError(t, err)
		assert.Equal(t, "env-conn", name)
	})
}

func TestPodmanOperatorRemoteGuard(t *testing.T) {
	cwd := t.TempDir()
	binDir := t.TempDir()
	argLog := filepath.Join(cwd, "args.log")

	writeCompose(t, cwd, `
name: pod-app
services:
  web:
    image: nginx:1.27
    volumes:
      - ./data:/data
`)
	// podman with working `compose version`; ps answers the project-label probe.
	writeFakeBin(t, binDir, "podman", `
if [ "$1" = "info" ]; then exit 0; fi
if [ "$1" = "compose" ] && [ "$2" = "version" ]; then exit 0; fi
if [ "$1" = "ps" ]; then echo '[{"Names":["pod-app_web_1"]}]'; exit 0; fi
printf 'CONN=%s ARGS=%s\n' "${CONTAINER_CONNECTION:-}" "$*" >> "`+argLog+`"
exit 0
`)
	t.Setenv("PATH", binDir)
	t.Setenv("CONTAINER_CONNECTION", "")
	t.Setenv("CONTAINER_HOST", "")

	eng := octo.NewEngine(cwd, []string{"up", "-d"})
	eng.RenderFunc = testRender
	eng.GlobalConfigPath = ""
	var out bytes.Buffer
	eng.Out = &out
	eng.In = strings.NewReader("remote-pod\n")

	op, err := operator.NewOperator("podman", eng)
	require.NoError(t, err)
	require.True(t, op.Available(context.Background()))

	exists, err := op.Exists(context.Background(), "pod-app", "default@podman")
	require.NoError(t, err)
	require.True(t, exists)

	// Local run succeeds via `podman compose`.
	require.NoError(t, op.Run(context.Background(), "default@podman"))
	logBytes, err := os.ReadFile(argLog)
	require.NoError(t, err)
	require.Contains(t, string(logBytes), "ARGS=compose -f "+filepath.Join(cwd, "builds", "default@podman", "pod-app", "compose.yaml")+" up -d")

	// Remote connection + local bind mount fails with ErrRemoteLocalFiles before calling engine.
	eng.In = strings.NewReader("remote-pod\n")
	require.NoError(t, op.Init(context.Background(), "prod@podman"))
	savedConn, err := octo.ReadVar(eng.TargetDir("prod@podman"), "connection")
	require.NoError(t, err)
	require.Equal(t, "remote-pod", savedConn)

	err = op.Run(context.Background(), "prod@podman")
	require.ErrorIs(t, err, octo.ErrRemoteLocalFiles)

	// Remote connection WITHOUT local files succeeds.
	writeCompose(t, cwd, `
name: pod-app
services:
  web:
    image: nginx:1.27
`)
	require.NoError(t, op.Run(context.Background(), "prod@podman"))
	logBytes, err = os.ReadFile(argLog)
	require.NoError(t, err)
	require.Contains(t, string(logBytes), "CONN=remote-pod ARGS=compose -f ")
}

func TestDockerOperatorRemoteGuardAndLifecycle(t *testing.T) {
	cwd := t.TempDir()
	binDir := t.TempDir()
	argLog := filepath.Join(cwd, "args.log")

	writeCompose(t, cwd, `
name: doc-app
services:
  web:
    image: nginx:1.27
    secrets: [pw]
secrets:
  pw:
    file: ./secrets/pw
`)
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "secrets"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "secrets", "pw"), []byte("secret"), 0o600))

	writeFakeBin(t, binDir, "docker", `
printf 'CTX=%s ARGS=%s\n' "${DOCKER_CONTEXT:-}" "$*" >> "`+argLog+`"
if [ "$1" = "compose" ] && [ "$2" = "ls" ]; then echo '[{"Name":"doc-app"}]'; fi
`)
	t.Setenv("PATH", binDir)
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "")

	eng := octo.NewEngine(cwd, []string{"up", "-d"})
	eng.RenderFunc = testRender
	eng.GlobalConfigPath = ""
	var out bytes.Buffer
	eng.Out = &out
	eng.In = strings.NewReader("prod-ctx\n")

	op, err := operator.NewOperator("docker", eng)
	require.NoError(t, err)
	require.True(t, op.Available(context.Background()))

	// Local docker run succeeds even with local secret files.
	require.NoError(t, op.Run(context.Background(), "default@docker"))

	// Remote DOCKER_CONTEXT returns ErrRemoteLocalFiles.
	eng.In = strings.NewReader("prod-ctx\n")
	require.NoError(t, op.Init(context.Background(), "prod@docker"))
	savedCtx, err := octo.ReadVar(eng.TargetDir("prod@docker"), "context")
	require.NoError(t, err)
	require.Equal(t, "prod-ctx", savedCtx)

	err = op.Run(context.Background(), "prod@docker")
	require.ErrorIs(t, err, octo.ErrRemoteLocalFiles)

	// Remote DOCKER_HOST (ssh://) also fails with ErrRemoteLocalFiles.
	t.Setenv("DOCKER_HOST", "ssh://ops@prod.example.com")
	err = op.Run(context.Background(), "default@docker")
	require.ErrorIs(t, err, octo.ErrRemoteLocalFiles)

	// Local unix:// DOCKER_HOST is allowed.
	t.Setenv("DOCKER_HOST", "unix:///var/run/docker.sock")
	require.NoError(t, op.Run(context.Background(), "default@docker"))
}

func TestOperatorRuntimeCacheAndPodmanComposePreference(t *testing.T) {
	t.Run("restart uses EnsureRendered without re-rendering existing build", func(t *testing.T) {
		cwd := t.TempDir()
		binDir := t.TempDir()
		cached := filepath.Join(cwd, "builds", "default@docker", "cached", "compose.yaml")
		require.NoError(t, os.MkdirAll(filepath.Dir(cached), 0o750))
		require.NoError(t, os.WriteFile(cached, []byte("# kept\nname: cached\n"), 0o600))
		writeFakeBin(t, binDir, "docker", `exit 0`)
		t.Setenv("PATH", binDir)
		t.Setenv("DOCKER_CONTEXT", "")
		t.Setenv("DOCKER_HOST", "")

		eng := octo.NewEngine(cwd, []string{"restart", "web"})
		eng.RenderFunc = testRender
		eng.GlobalConfigPath = ""
		op, err := operator.NewOperator("docker", eng)
		require.NoError(t, err)
		require.NoError(t, op.Run(context.Background(), "default@docker"))

		data, err := os.ReadFile(cached)
		require.NoError(t, err)
		require.Contains(t, string(data), "# kept")
	})

	t.Run("podman prefers podman compose when available and Init skips default local", func(t *testing.T) {
		cwd := t.TempDir()
		binDir := t.TempDir()
		argLog := filepath.Join(cwd, "podman.log")
		writeCompose(t, cwd, "name: p\nservices:\n  web:\n    image: nginx\n")
		writeFakeBin(t, binDir, "podman", `
if [ "$1" = "info" ] || [ "$2" = "version" ]; then exit 0; fi
printf '%s\n' "$*" >> "`+argLog+`"
`)
		t.Setenv("PATH", binDir)
		t.Setenv("CONTAINER_CONNECTION", "")
		t.Setenv("CONTAINER_HOST", "")

		eng := octo.NewEngine(cwd, []string{"up"})
		eng.RenderFunc = testRender
		eng.GlobalConfigPath = ""
		var out bytes.Buffer
		eng.Out = &out
		eng.In = strings.NewReader("\n")

		op, err := operator.NewOperator("podman", eng)
		require.NoError(t, err)
		require.NoError(t, op.Init(context.Background(), "default@podman"))
		val, err := octo.ReadVar(eng.TargetDir("default@podman"), "connection")
		require.NoError(t, err)
		require.Empty(t, val)

		require.NoError(t, op.Run(context.Background(), "default@podman"))
		data, err := os.ReadFile(argLog)
		require.NoError(t, err)
		require.Contains(t, string(data), "compose -f ")
	})
}

func TestRunPhaseRunsStepsInOrderAndStopsAtTheFirstFailure(t *testing.T) {
	cwd := t.TempDir()
	binDir := t.TempDir()
	argLog := filepath.Join(cwd, "args.log")

	writeCompose(t, cwd, `
name: phase-app
x-octocompose:
  lifecycle:
    steps:
      first:
        image:   docker.io/library/busybox:1.36
        volumes: ["data:/data"]
        command: ["sh", "-c", "true"]
      second:
        image:   docker.io/library/busybox:1.36
        volumes: ["data:/data"]
        command: ["sh", "-c", "exit 3"]
      third:
        image:   docker.io/library/busybox:1.36
        volumes: ["data:/data"]
        command: ["sh", "-c", "true"]
    run:
      "pre-upgrade":  ["first"]
      "post-upgrade": ["first", "second", "third"]
volumes:
  data: {}
services:
  web:
    image: docker.io/library/nginx:1.27
`)
	writeFakeBin(t, binDir, "incus-compose", `
printf 'ARGS=%s\n' "$*" >> "`+argLog+`"
case "$*" in
  *"run --rm post-upgrade-2"*) exit 3 ;;
esac
`)
	t.Setenv("PATH", binDir)

	eng := octo.NewEngine(cwd, []string{"up", "-d"})
	eng.GlobalConfigPath = ""
	eng.RenderFunc = testRender

	op, err := operator.NewOperator("incus", eng)
	require.NoError(t, err)

	res, err := eng.Render(context.Background(), "default@incus")
	require.NoError(t, err)
	require.Equal(t, []octo.Step{
		{Phase: "pre-upgrade", Address: "first", Service: "pre-upgrade-1"},
		{Phase: "post-upgrade", Address: "first", Service: "post-upgrade-1"},
		{Phase: "post-upgrade", Address: "second", Service: "post-upgrade-2"},
		{Phase: "post-upgrade", Address: "third", Service: "post-upgrade-3"},
	}, res.Steps)

	err = eng.RunPhase(context.Background(), "default@incus", op, res, "pre-upgrade", octo.RunPhaseOptions{})
	require.NoError(t, err)

	phaseFile := filepath.Join(res.BuildDir, "octo_phases", "pre-upgrade.yaml")
	logBytes, err := os.ReadFile(argLog)
	require.NoError(t, err)
	require.Contains(t, string(logBytes), "-f "+res.ComposeFile+" -f "+phaseFile+" --os-env run --rm pre-upgrade-1\n")

	// The step loop stops at the first non-zero exit and names the step.
	runErr := eng.RunPhase(context.Background(), "default@incus", op, res, "post-upgrade", octo.RunPhaseOptions{})
	require.Error(t, runErr)
	require.Contains(t, runErr.Error(), "post-upgrade step second (post-upgrade-2")
	require.Contains(t, runErr.Error(), "post-upgrade.yaml")

	logBytes, err = os.ReadFile(argLog)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	require.Len(t, lines, 3, "two post-upgrade steps ran, the third never did: %v", lines)
	require.Contains(t, lines[1], "run --rm post-upgrade-1")
	require.Contains(t, lines[2], "run --rm post-upgrade-2")

	// The phase run leaves the engine's own argv and files alone.
	require.Equal(t, []string{"up", "-d"}, eng.Args)
	require.Empty(t, eng.Files)
}

func TestRunPhaseIgnoresAPhaseTheRenderDoesNotDeclare(t *testing.T) {
	cwd := t.TempDir()
	binDir := t.TempDir()
	argLog := filepath.Join(cwd, "args.log")

	writeCompose(t, cwd, `
name: phase-app
services:
  web:
    image: docker.io/library/nginx:1.27
`)
	writeFakeBin(t, binDir, "incus-compose", `printf 'ARGS=%s\n' "$*" >> "`+argLog+`"`)
	t.Setenv("PATH", binDir)

	eng := octo.NewEngine(cwd, nil)
	eng.GlobalConfigPath = ""
	eng.RenderFunc = testRender

	op, err := operator.NewOperator("incus", eng)
	require.NoError(t, err)

	res, err := eng.Render(context.Background(), "default@incus")
	require.NoError(t, err)
	require.Empty(t, res.Steps)

	err = eng.RunPhase(context.Background(), "default@incus", op, res, "post-upgrade", octo.RunPhaseOptions{})
	require.NoError(t, err)
	require.NoFileExists(t, argLog)
}

func TestRunPhaseKeepGoingRunsEveryStepAndCapturesOutput(t *testing.T) {
	cwd := t.TempDir()
	binDir := t.TempDir()
	argLog := filepath.Join(cwd, "args.log")

	writeCompose(t, cwd, `
name: phase-app
x-octocompose:
  lifecycle:
    steps:
      first:
        image:   docker.io/library/busybox:1.36
        volumes: ["data:/data"]
        command: ["sh", "-c", "true"]
      second:
        image:   docker.io/library/busybox:1.36
        volumes: ["data:/data"]
        command: ["sh", "-c", "exit 3"]
      third:
        image:   docker.io/library/busybox:1.36
        volumes: ["data:/data"]
        command: ["sh", "-c", "true"]
    run:
      test: ["first", "second", "third"]
volumes:
  data: {}
services:
  web:
    image: docker.io/library/nginx:1.27
`)
	writeFakeBin(t, binDir, "incus-compose", `
printf 'ARGS=%s\n' "$*" >> "`+argLog+`"
case "$*" in
  *"run --rm --no-deps test-2"*) echo "boom"; exit 3 ;;
  *"run --rm --no-deps"*) echo "step says hi" ;;
esac
`)
	t.Setenv("PATH", binDir)

	eng := octo.NewEngine(cwd, []string{"up", "-d"})
	eng.GlobalConfigPath = ""
	eng.RenderFunc = testRender
	var streamed bytes.Buffer
	eng.Out = &streamed

	op, err := operator.NewOperator("incus", eng)
	require.NoError(t, err)

	res, err := eng.Render(context.Background(), "default@incus")
	require.NoError(t, err)

	results := make(chan octo.StepResult, len(res.Steps))
	runErr := eng.RunPhase(context.Background(), "default@incus", op, res, "test", octo.RunPhaseOptions{
		NoDeps: true, KeepGoing: true, Results: results,
	})
	require.EqualError(t, runErr, "1 of 3 test steps failed")

	// A plain count, not the step's exit error: an aggregated run must not
	// propagate a step's exit code to the process exit status.
	var exitErr *exec.ExitError
	require.False(t, errors.As(runErr, &exitErr))

	var got []octo.StepResult
	for r := range results {
		got = append(got, r)
	}
	require.Equal(t, []octo.StepResult{
		{Address: "first", Ok: true, Exit: 0, Output: "step says hi\n"},
		{Address: "second", Ok: false, Exit: 3, Output: "boom\n"},
		{Address: "third", Ok: true, Exit: 0, Output: "step says hi\n"},
	}, got)

	// Output still streams to the engine's writer while being captured.
	require.Contains(t, streamed.String(), "step says hi")
	require.Contains(t, streamed.String(), "boom")

	// Every step ran with --no-deps, in declared order, past the failure.
	logBytes, err := os.ReadFile(argLog)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	require.Len(t, lines, 3)
	require.Contains(t, lines[0], "run --rm --no-deps test-1")
	require.Contains(t, lines[1], "run --rm --no-deps test-2")
	require.Contains(t, lines[2], "run --rm --no-deps test-3")

	// The phase run leaves the engine's own state alone.
	require.Equal(t, []string{"up", "-d"}, eng.Args)
	require.Empty(t, eng.Files)
	require.Same(t, &streamed, eng.Out)
	require.Same(t, os.Stderr, eng.Err)
}
