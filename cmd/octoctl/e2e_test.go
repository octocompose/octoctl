package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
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
	EnvE2E         = "OCTOCTL_TEST_E2E"
	EnvE2EOperator = "OCTOCTL_TEST_E2E_OPERATOR"
)

// skipE2E skips a remote end-to-end test unless asked for. Opposite polarity
// to the default: an e2e test runs only when the env var is set.
func skipE2E(t *testing.T) {
	t.Helper()

	if v, _ := os.LookupEnv(EnvE2E); v == "" {
		t.Skip("remote end-to-end test: set " + EnvE2E + "=1, or run `just test-e2e`")
	}
}

// e2eOperator picks the engine to run against: EnvE2EOperator when set,
// otherwise the first available in reverse-popularity order. Skips when none
// is installed and reachable.
func e2eOperator(t *testing.T) octo.Operator {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	eng := octo.NewEngine(t.TempDir(), nil)
	if name, _ := os.LookupEnv(EnvE2EOperator); strings.TrimSpace(name) != "" {
		op, err := operator.NewOperator(strings.TrimSpace(name), eng)
		require.NoError(t, err)
		if !op.Available(ctx) {
			t.Skipf("engine %q from %s is not available", name, EnvE2EOperator)
		}
		return op
	}

	for _, op := range operator.All(eng) {
		if op.Available(ctx) {
			return op
		}
	}

	t.Skip("no compose engine available")
	return nil
}

// TestE2EStageNames pins the literals: the other half of the contract is in
// the justfile, which no Go test can read.
func TestE2EStageNames(t *testing.T) {
	assert.Equal(t, "OCTOCTL_TEST_E2E", EnvE2E, "justfile test-e2e sets this")
	assert.Equal(t, "OCTOCTL_TEST_E2E_OPERATOR", EnvE2EOperator)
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

// TestE2ERemoteUpPsExecLogsDown drives the real CLI path against a real
// Compose engine: render, up, ps, exec, logs, down.
func TestE2ERemoteUpPsExecLogsDown(t *testing.T) {
	skipE2E(t)
	op := e2eOperator(t)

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
	require.Contains(t, out, "Running")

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
}

func randHex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
