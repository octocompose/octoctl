package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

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
