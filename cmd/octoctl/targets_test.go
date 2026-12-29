package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/testutil"
)

func TestOctoTargets(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("OCTOCOMPOSE_PROJECT_DIRECTORY", "")

	runCmd := func(cwd string, args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, args)
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), err
	}

	// A deployment with three target dirs, one malformed (no @operator).
	dir := t.TempDir()
	testutil.DeploymentRepo(t, dir)
	for _, name := range []string{"prod@docker", "default@incus", "malformed"} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "octocompose", "targets", name), 0o750))
	}

	// Lists the valid targets sorted, one per line, skipping malformed dirs.
	out, err := runCmd(dir, "octo", "targets")
	require.NoError(t, err)
	require.Equal(t, "default@incus\nprod@docker\n", out)

	// -P after octo lists another deployment's targets from elsewhere.
	out, err = runCmd(t.TempDir(), "octo", "-P", dir, "targets")
	require.NoError(t, err)
	require.Equal(t, "default@incus\nprod@docker\n", out)

	// A deployment without targets lists nothing.
	empty := t.TempDir()
	testutil.DeploymentRepo(t, empty)
	out, err = runCmd(empty, "octo", "targets")
	require.NoError(t, err)
	require.Empty(t, out)

	// Outside a deployment the command errors like the other deployment
	// commands instead of listing nothing.
	_, err = runCmd(t.TempDir(), "octo", "targets")
	require.Error(t, err)
	require.Contains(t, err.Error(), "not a git repository")
}
