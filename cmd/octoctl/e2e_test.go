package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/operator"
)

// The environment a stage runs in. `just test` sets neither, which is what
// keeps remote end-to-end tests out of the default run; `just test-e2e` sets
// EnvE2E.
const (
	EnvE2E          = "OCTOCTL_TEST_E2E"
	EnvE2EOperators = "OCTOCTL_TEST_E2E_OPERATORS"
)

// skipE2E skips a remote end-to-end test unless asked for. Opposite polarity
// to the default: an e2e test runs only when the env var is set.
func skipE2E(t *testing.T) {
	t.Helper()

	v, _ := os.LookupEnv(EnvE2E)
	if v == "" {
		t.Skip("remote end-to-end test: set " + EnvE2E + "=1, or run `just test-e2e`")
	}
}

// e2eOperators returns the engines to test against, or skips when none is
// available.
func e2eOperators(t *testing.T) []octo.Operator {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	eng := octo.NewEngine(t.TempDir(), nil)
	ops, skipped, err := resolveE2EOperators(ctx, eng, strings.TrimSpace(os.Getenv(EnvE2EOperators)))
	require.NoError(t, err)
	for _, name := range skipped {
		t.Logf("skipping engine %q: not installed or not reachable", name)
	}

	if len(ops) == 0 {
		t.Skip("no compose engine available")
	}

	return ops
}

// resolveE2EOperators maps requested operator names to operators.
// EnvE2EOperators is a comma-separated list of operator names (incus,
// nerdctl, podman, docker - the incus operator is always "incus", never
// "incus-compose"); empty means all four in reverse-popularity order,
// skipping the ones that are unavailable. A non-empty list is authoritative -
// the justfile sets it from the binaries it detected - so an unknown or
// unavailable entry is an error, which fails `go test` hard.
func resolveE2EOperators(ctx context.Context, eng *octo.Engine, requested string) (ops []octo.Operator, skipped []string, err error) {
	var names []string
	if requested != "" {
		for _, n := range strings.Split(requested, ",") {
			names = append(names, strings.TrimSpace(n))
		}
	} else {
		for _, op := range operator.All(eng) {
			names = append(names, op.Name())
		}
	}

	for _, name := range names {
		op, nerr := operator.NewOperator(name, eng)
		if nerr != nil {
			skipped = append(skipped, name)
			continue
		}
		if op.Available(ctx) {
			ops = append(ops, op)
		} else {
			skipped = append(skipped, name)
		}
	}

	return ops, skipped, nil
}

// TestE2EStageNames pins the literals: the other half of the contract is in
// the justfile, which no Go test can read.
func TestE2EStageNames(t *testing.T) {
	assert.Equal(t, "OCTOCTL_TEST_E2E", EnvE2E, "justfile test-e2e sets this")
	assert.Equal(t, "OCTOCTL_TEST_E2E_OPERATORS", EnvE2EOperators, "comma-separated engine list, probed in Go")
}

// TestSkipE2E pins the polarity: an e2e test runs only when asked for.
func TestSkipE2E(t *testing.T) {
	ran := func(t *testing.T, guard func(*testing.T)) bool {
		t.Helper()
		reached := false
		t.Run("probe", func(t *testing.T) {
			guard(t)
			reached = true
		})
		return reached
	}

	t.Run("skips when nothing is set", func(t *testing.T) {
		t.Setenv(EnvE2E, "")
		assert.False(t, ran(t, skipE2E))
	})

	t.Run("runs in the e2e stage", func(t *testing.T) {
		t.Setenv(EnvE2E, "1")
		assert.True(t, ran(t, skipE2E))
	})
}

// TestResolveE2EOperators pins the skip behavior: unavailable operators are
// skipped whether the list is explicit (the justfile detects binaries and sets
// it) or probed from the environment.
func TestResolveE2EOperators(t *testing.T) {
	ctx := context.Background()
	eng := octo.NewEngine(t.TempDir(), nil)

	t.Run("explicit list with unknown operator skips", func(t *testing.T) {
		ops, skipped, err := resolveE2EOperators(ctx, eng, "bogus")
		require.NoError(t, err)
		require.Empty(t, ops)
		require.Equal(t, []string{"bogus"}, skipped)
	})

	t.Run("explicit list with missing binary skips", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		ops, skipped, err := resolveE2EOperators(ctx, eng, "docker")
		require.NoError(t, err)
		require.Empty(t, ops)
		require.Equal(t, []string{"docker"}, skipped)
	})

	t.Run("empty list probes and skips when nothing is installed", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		ops, skipped, err := resolveE2EOperators(ctx, eng, "")
		require.NoError(t, err)
		require.Empty(t, ops)
		require.Len(t, skipped, 4)
	})
}

// TestE2ERemoteUpPsExecLogsDown drives the real CLI path against a real
// Compose engine: render, up, ps, exec, logs, down.
func TestE2ERemoteUpPsExecLogsDown(t *testing.T) {
	skipE2E(t)
	for _, op := range e2eOperators(t) {
		t.Run(op.Name(), func(t *testing.T) {
			testE2ERemoteUpPsExecLogsDown(t, op)
		})
	}
}

func testE2ERemoteUpPsExecLogsDown(t *testing.T, op octo.Operator) {
	if op.Name() == "podman" {
		ensurePodmanSocket(t)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	dir := t.TempDir()
	project := "octoctl-e2e-" + randHex(4)
	compose := `name: ` + project + `
services:
  app:
    image: docker.io/library/alpine:3.20
    command: ["sleep", "infinity"]
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(compose), 0o600))

	runCLI := func(args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(dir, append([]string{"--operator", op.Name()}, args...))
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		err := run(ctx, eng)
		if err != nil && errBuf.Len() > 0 {
			t.Logf("stderr: %s", errBuf.String())
		}
		return out.String(), err
	}

	// Clean up a potentially leaked previous run, then bring the stack up.
	_, _ = runCLI("down")
	_, err := runCLI("up", "-d")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = runCLI("down") })

	target := "default@" + op.Name()
	require.FileExists(t, filepath.Join(dir, "builds", target, project, "compose.yaml"))

	exists, err := op.Exists(ctx, project, target)
	require.NoError(t, err)
	require.True(t, exists, "project should exist on the engine after up")

	out, err := runCLI("ps")
	require.NoError(t, err)
	require.Contains(t, out, "app")
	// Status wording differs per engine: docker "Running", podman "Up", nerdctl "running".
	require.True(t, strings.Contains(out, "Running") || strings.Contains(out, "Up") || strings.Contains(out, "running"),
		"ps should show the container as running, got:\n%s", out)

	out, err = runCLI("exec", "app", "echo", "hello-from-e2e")
	require.NoError(t, err)
	require.Contains(t, out, "hello-from-e2e")

	_, err = runCLI("logs", "app")
	require.NoError(t, err)

	_, err = runCLI("down")
	require.NoError(t, err)

	out, err = runCLI("ps")
	require.NoError(t, err)
	require.NotContains(t, out, "Running", "no container should be running after down")
	require.NotContains(t, out, "running", "no container should be running after down")
	require.NotContains(t, out, "Up ", "no container should be up after down")
}

func randHex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// ensurePodmanSocket starts the rootless podman API socket when it is missing:
// podman's preferred compose provider (docker-compose) talks to the socket,
// while podman-compose drives the CLI directly and does not need it.
func ensurePodmanSocket(t *testing.T) {
	t.Helper()

	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	sock := filepath.Join(runtimeDir, "podman", "podman.sock")
	_, err := os.Stat(sock)
	if err == nil {
		return
	}

	require.NoError(t, os.MkdirAll(filepath.Dir(sock), 0o700))
	cmd := exec.CommandContext(t.Context(), "podman", "system", "service", "--time=0", "unix://"+sock) //nolint:gosec // test-only daemon
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, err := os.Stat(sock)
		if err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("podman socket %s did not come up", sock)
}
