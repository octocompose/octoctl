package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

const testCmdCompose = `name: phase-app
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
    run:
      test: ["first", "second"]
volumes:
  data: {}
services:
  web:
    image: docker.io/library/nginx:1.27
`

const testCmdNoLifecycleCompose = `name: phase-app
services:
  web:
    image: docker.io/library/nginx:1.27
`

// setupTestCmd writes the deployment and puts a fake incus-compose on PATH
// that logs every call; projectUp controls what the ls probe answers.
func setupTestCmd(t *testing.T, compose string, projectUp bool) (cwd string, callLog string) {
	t.Helper()

	cwd = t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte(compose), 0o600))

	lsJSON := "[]"
	if projectUp {
		lsJSON = `[{"Name":"phase-app"}]`
	}

	binDir := t.TempDir()
	callLog = filepath.Join(cwd, "engine.log")
	writeFakeBin(t, binDir, "incus-compose", `
printf '%s\n' "$*" >> "`+callLog+`"
case "$*" in
  "ls --all --format json") echo '`+lsJSON+`'; exit 0 ;;
  *"run --rm --no-deps test-2"*) echo "boom"; exit 3 ;;
  *"run --rm --no-deps"*) echo "step says hi"; exit 0 ;;
esac
exit 0
`)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	return cwd, callLog
}

func TestTestCmdNoStepsDeclared(t *testing.T) {
	cwd, callLog := setupTestCmd(t, testCmdNoLifecycleCompose, true)

	out, err := runCmdAt(t, cwd, "", "octo", "test", "--target", "default@incus")
	require.NoError(t, err)
	require.Equal(t, "no test steps declared\n", out)

	// Nothing to test means no probe: the engine is never invoked.
	require.NoFileExists(t, callLog)
}

func TestTestCmdRefusesWhenProjectNotUp(t *testing.T) {
	cwd, callLog := setupTestCmd(t, testCmdCompose, false)

	_, err := runCmdAt(t, cwd, "", "octo", "test", "--target", "default@incus")
	require.Error(t, err)

	var coder cli.ExitCoder
	require.ErrorAs(t, err, &coder)
	require.Equal(t, 2, coder.ExitCode())
	require.Contains(t, coder.Error(), "project phase-app is not up on default@incus")

	// The refusal happens before any step runs.
	logBytes, readErr := os.ReadFile(callLog)
	require.NoError(t, readErr)
	require.NotContains(t, string(logBytes), "run --rm")
}

func TestTestCmdAggregatesFailures(t *testing.T) {
	cwd, callLog := setupTestCmd(t, testCmdCompose, true)

	out, err := runCmdAt(t, cwd, "", "octo", "test", "--target", "default@incus")
	require.EqualError(t, err, "1 of 2 test steps failed")

	// The aggregated error must not carry the step's exit error, or the
	// process would exit with the step's code instead of 1.
	var exitErr *exec.ExitError
	require.False(t, errors.As(err, &exitErr))

	require.Contains(t, out, "ok first\n")
	require.Contains(t, out, "not ok second (exit 3)\n")
	require.Contains(t, out, "boom\n")
	// Quiet: a passing step's output is captured, not streamed.
	require.NotContains(t, out, "step says hi")

	// Both steps ran with --no-deps, in declared order, past the failure.
	logBytes, readErr := os.ReadFile(callLog)
	require.NoError(t, readErr)
	log := string(logBytes)
	require.Contains(t, log, "run --rm --no-deps test-1")
	require.Contains(t, log, "run --rm --no-deps test-2")
}

func TestTestCmdVerboseStreamsStepOutput(t *testing.T) {
	cwd, _ := setupTestCmd(t, testCmdCompose, true)

	out, err := runCmdAt(t, cwd, "", "octo", "test", "--target", "default@incus", "--verbose")
	require.EqualError(t, err, "1 of 2 test steps failed")
	require.Contains(t, out, "step says hi")
}

func TestTestCmdJSON(t *testing.T) {
	cwd, _ := setupTestCmd(t, testCmdCompose, true)

	out, err := runCmdAt(t, cwd, "", "octo", "test", "--target", "default@incus", "--json")
	require.EqualError(t, err, "1 of 2 test steps failed")
	cliSnapshotter.SnapshotT(t, normalizeCLI(out, cwd, nil))
}
