package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	octogit "github.com/octocompose/octo/git"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/testutil"
)

func TestPassThroughVerifiesTheDeployment(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("CONTAINER_CONNECTION", "")
	t.Setenv("CONTAINER_HOST", "")

	binDir := t.TempDir()
	callLog := filepath.Join(t.TempDir(), "engine.log")
	for _, name := range []string{"incus-compose", "podman", "docker"} {
		writeFakeBin(t, binDir, name, `
if [ "$2" = "version" ]; then exit 0; fi
printf '%s\n' "$*" >> "`+callLog+`"`)
	}
	path, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+path)

	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte("name: demo\nservices:\n  web:\n    image: nginx:1.27\n"), 0o600))
	testutil.DeploymentRepo(t, cwd)

	runEngine := func(t *testing.T, args ...string) (bool, error) {
		t.Helper()
		require.NoError(t, os.RemoveAll(callLog))
		eng := octo.NewEngine(cwd, args)
		eng.GlobalConfigPath = ""
		eng.Out = &bytes.Buffer{}
		eng.Err = &bytes.Buffer{}
		err := run(t.Context(), eng)
		_, statErr := os.Stat(callLog)

		return statErr == nil, err
	}

	operators := []string{"incus", "podman", "docker"}
	commands := [][]string{{"up", "-d"}, {"down"}, {"logs"}, {"scale", "web=2"}, {"exec", "web", "ls", "--help"}, {"run", "--rm", "web", "sh", "-h"}, {"volumes", "ls"}, {"-p", "ls", "up"}, {"--future-flag", "ls", "up"}, {"ls"}, {"up", "--help"}, {"--help"}, {"--version"}, {"healthd", "status"}, {"self-update"}, {"frobnicate"}}

	requireRefused := func(t *testing.T) {
		t.Helper()
		head := testutil.RunGit(t, cwd, "rev-parse", "HEAD")
		for _, op := range operators {
			for _, command := range commands {
				called, err := runEngine(t, append([]string{"-o", op}, command...)...)
				require.ErrorIs(t, err, octogit.ErrUnsignedCommit, "%s %v", op, command)
				require.ErrorContains(t, err, head)
				require.ErrorContains(t, err, "can still be called directly")
				require.False(t, called, "%s %v reached the engine", op, command)
			}
		}
	}

	testutil.RunGit(t, cwd, "commit", "--no-gpg-sign", "--allow-empty", "-m", "unsigned")
	requireRefused(t)
	require.NoDirExists(t, filepath.Join(cwd, "builds"), "a refused command must not render")

	testutil.RunGit(t, cwd, "commit", "--amend", "--no-edit", "--allow-empty", "-S")
	for _, op := range operators {
		for _, command := range commands {
			called, err := runEngine(t, append([]string{"-o", op}, command...)...)
			require.NoError(t, err, "%s %v", op, command)
			require.True(t, called, "%s %v", op, command)
		}
	}
	require.DirExists(t, filepath.Join(cwd, "builds"))

	testutil.RunGit(t, cwd, "commit", "--no-gpg-sign", "--allow-empty", "-m", "unsigned")
	requireRefused(t)
}

func TestPassThroughWarnsAboutUncommittedChanges(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "")
	binDir := t.TempDir()
	writeFakeBin(t, binDir, "docker", "exit 0")
	path, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+path)

	cwd := t.TempDir()
	compose := []byte("name: demo\nservices:\n  web:\n    image: nginx:1.27\n")
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), compose, 0o600))

	stderr := func(t *testing.T, command string) string {
		t.Helper()
		var errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, []string{"-o", "docker", command})
		eng.GlobalConfigPath = ""
		eng.Out = &bytes.Buffer{}
		eng.Err = &errBuf
		require.NoError(t, run(t.Context(), eng))

		return errBuf.String()
	}

	require.NotContains(t, stderr(t, "up"), "uncommitted", "a plain project")

	testutil.DeploymentRepo(t, cwd)
	require.NotContains(t, stderr(t, "up"), "uncommitted")

	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), append(compose, "# edited\n"...), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.docker.yaml"), []byte("services: {}\n"), 0o600))
	require.Contains(t, stderr(t, "up"), "warning: uncommitted changes, not covered by the signature check: compose.docker.yaml, compose.yaml\n")
	require.NotContains(t, stderr(t, "down"), "uncommitted", "down uses the last build")

	for i := range 10 {
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "a"+strconv.Itoa(i)), nil, 0o600))
	}
	require.Contains(t, stderr(t, "up"), "a9 and 2 more\n")
}

func TestOctoTestAndBackupVerifyTheDeployment(t *testing.T) {
	cwd, callLog := setupTestCmd(t, testCmdNoLifecycleCompose, true)
	testutil.DeploymentRepo(t, cwd)

	commands := [][]string{{"octo", "test"}}
	for _, name := range []string{"create", "list", "verify", "restore", "delete"} {
		commands = append(commands, []string{"octo", "backup", name})
	}
	commands = append(commands, []string{"octo", "backup", "create", "--help"})

	runOcto := func(t *testing.T, command []string) (string, error) {
		t.Helper()
		var errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, append([]string{"-t", "default@incus"}, command...))
		eng.GlobalConfigPath = ""
		eng.Out = &bytes.Buffer{}
		eng.Err = &errBuf
		err := run(t.Context(), eng)

		return errBuf.String(), err
	}

	testutil.RunGit(t, cwd, "commit", "--no-gpg-sign", "--allow-empty", "-m", "unsigned")
	for _, command := range commands {
		_, err := runOcto(t, command)
		require.ErrorIs(t, err, octogit.ErrUnsignedCommit, "%v", command)
		require.ErrorContains(t, err, "nothing was run", "%v", command)
	}
	require.NoFileExists(t, callLog, "a refused command reached the engine")
	require.NoDirExists(t, filepath.Join(cwd, "builds"), "a refused command must not render")

	testutil.RunGit(t, cwd, "commit", "--amend", "--no-edit", "--allow-empty", "-S")
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte(testCmdNoLifecycleCompose+"# edited\n"), 0o600))
	for _, command := range commands {
		stderr, err := runOcto(t, command)
		require.NoError(t, err, "%v", command)
		if command[1] == "test" {
			require.Contains(t, stderr, "uncommitted changes, not covered by the signature check: compose.yaml")
		} else {
			require.NotContains(t, stderr, "uncommitted", "%v", command)
		}
	}
	require.FileExists(t, callLog)
}

func TestPassThroughFiles(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")
	binDir := t.TempDir()
	callLog := filepath.Join(t.TempDir(), "engine.log")
	writeFakeBin(t, binDir, "incus-compose", `printf '%s\n' "$*" > "`+callLog+`"`)
	path, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+path)

	cwd := t.TempDir()
	argv := func(t *testing.T, args ...string) string {
		t.Helper()
		_, err := runCmdAt(t, cwd, "", append([]string{"-o", "incus"}, args...)...)
		require.NoError(t, err)
		logged, err := os.ReadFile(callLog)
		require.NoError(t, err)

		return string(logged)
	}

	require.Equal(t, "healthd status\n", argv(t, "healthd", "status"), "without a project")
	require.Equal(t, "ls\n", argv(t, "ls"), "without a project")
	require.NoDirExists(t, filepath.Join(cwd, "builds"))

	compose := filepath.Join(cwd, "compose.yaml")
	require.NoError(t, os.WriteFile(compose, []byte("name: demo\nservices:\n  web:\n    image: nginx:1.27\n"), 0o600))
	require.Equal(t, "up --help\n", argv(t, "up", "--help"))
	require.NoDirExists(t, filepath.Join(cwd, "builds"))

	build := filepath.Join(cwd, "builds", "default@incus", "demo", "compose.yaml")
	require.Equal(t, "-f "+build+" --os-env healthd status\n", argv(t, "healthd", "status"))

	require.NoError(t, os.WriteFile(compose, []byte("name: demo\nservices:\n  web:\n    image: nginx:1.28\n"), 0o600))
	argv(t, "frobnicate")
	rendered, err := os.ReadFile(build)
	require.NoError(t, err)
	require.Contains(t, string(rendered), "nginx:1.27", "an unlisted command uses the last build")

	argv(t, "--future-flag", "ls", "create")
	rendered, err = os.ReadFile(build)
	require.NoError(t, err)
	require.Contains(t, string(rendered), "nginx:1.28")
}
