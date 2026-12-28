package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/testutil"
)

// The upgrade-repo fixture's migrate chart, following the lifecycle test's
// apps/serve convention: the ref names the canonical repo, the rewrite points
// it at the local fixture copy.
const (
	migrateChartRef = "github.com/octocompose/charts/apps/migrate"
	migrateRepo     = "github.com/octocompose/charts"
	migrateSubpath  = "apps/migrate"
)

// TestE2EUpgradeMajorMigration drives the fixture chart across a major
// boundary on every configured Compose engine, v1.0.0/r1 -> v1.1.0/r1 ->
// v2.0.0/r1. busybox containers and marker files stand in for a real database
// migration: v1.1.0's pre-upgrade step (when: minor-upgrade) writes
// /old/minor-marker, and v2.0.0's pre-upgrade step (when: major-upgrade)
// copies /old/marker and /old/minor-marker into the new volume. What the
// markers contain after the upgrade proves which gate fired on which
// transition. Runs only under `just test-e2e`.
func TestE2EUpgradeMajorMigration(t *testing.T) {
	skipE2E(t)

	for _, op := range e2eOperators(t) {
		t.Run(op.Name(), func(t *testing.T) {
			testE2EUpgradeMajorMigration(t, op)
		})
	}
}

func testE2EUpgradeMajorMigration(t *testing.T, op octo.Operator) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	target := "default@" + op.Name()

	repoDir, _, _ := testutil.SignedChartsRepo(t, "upgrade-repo")
	rev := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")
	signersHash := testutil.SigningHash(t, repoDir, rev)

	deployDir := t.TempDir()
	// A random project name keeps a volume leaked by an interrupted run out
	// of this run's way: the marker assertions read volume state, so a fixed
	// name would let stale markers decide them.
	project := "octoctl-e2e-migrate-" + randHex(4)
	compose := `
name: ` + project + `
x-octocompose:
  charts:
    - chart: ` + migrateChartRef + `
  octoctl:
    repos:
      rewrite:
        ` + migrateRepo + `: ` + repoDir + `
`
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(compose), 0o600))
	require.NoError(t, shared.WriteSourcePin(deployDir, migrateRepo, shared.SourcePin{
		URL:         "https://" + migrateRepo + ".git",
		Branch:      "main",
		Revision:    rev,
		SignersHash: octogit.Hash(signersHash),
	}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, target, migrateRepo, migrateSubpath, shared.Version{
		Semver:   "v1.0.0",
		Revision: 1,
	}))

	// upgrade verifies and commits the deployment repository, so the
	// hand-assembled directory must become a signed git repo first.
	testutil.DeploymentRepo(t, deployDir)

	runCLI := func(args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(deployDir, append([]string{"--operator", op.Name()}, args...))
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		err := run(ctx, eng)
		if err != nil {
			// Log both streams on failure: a lifecycle step's own output
			// lands in stdout, the exec error in stderr.
			t.Logf("command %v failed\nstdout: %s\nstderr: %s", args, out.String(), errBuf.String())
		}
		return out.String(), err
	}

	// Bring up the initial v1.0.0 deployment.
	_, err := runCLI("up", "-d")
	require.NoError(t, err)
	// Teardown deletes the deployment: --volumes on every engine (incus
	// compose's down has no -v shorthand, so the long form), plus --project
	// on incus to remove the project entity itself - docker and podman have
	// no such flag.
	defer func() {
		args := []string{"down", "--volumes"}
		if op.Name() == "incus" {
			args = append(args, "--project")
		}
		out, downErr := runCLI(args...)
		if downErr != nil {
			t.Logf("teardown down failed: %v (%s)", downErr, out)
		}
	}()

	// Initial state: the v1.0.0 app wrote its version marker.
	out, err := runCLI("exec", "app", "cat", "/old/marker")
	require.NoError(t, err)
	require.Contains(t, out, "v1.0.0")

	// Dry-run prints the stepped plan: the latest minor of the previous
	// major before crossing the major boundary.
	out, err = runCLI("octo", "upgrade", "--dry-run", "--cache-dir", t.TempDir())
	require.NoError(t, err)
	require.Contains(t, out, "v1.0.0/r1 -> v1.1.0/r1 -> v2.0.0/r1")

	// Real upgrade to latest. --no-backup keeps the run hermetic: only the
	// incus operator has a backup extension, and its backup lands in a
	// <project>-backup project that down --project does not remove.
	out, err = runCLI("octo", "upgrade", "--no-backup", "--cache-dir", t.TempDir())
	require.NoError(t, err)
	t.Logf("upgrade output: %s", out)

	gotVer, err := shared.ReadTargetVersion(deployDir, target, migrateRepo, migrateSubpath)
	require.NoError(t, err)
	require.Equal(t, "v2.0.0/r1", gotVer.String(), "upgrade should land on the latest available version")

	// /new/marker says v1.1.0, not v1.0.0: the upgrade stepped through
	// v1.1.0 (whose app rewrote the marker) before the major-gated step
	// copied it into the new volume.
	out, err = runCLI("exec", "app", "cat", "/new/marker")
	require.NoError(t, err)
	require.Contains(t, out, "v1.1.0")

	// /new/minor-marker exists: the minor-gated step fired on the
	// v1.0.0 -> v1.1.0 transition, and the major-gated step carried it
	// forward.
	out, err = runCLI("exec", "app", "cat", "/new/minor-marker")
	require.NoError(t, err)
	require.Contains(t, out, "fired")

	// The stack must be running after the upgrade.
	out, err = runCLI("ps")
	require.NoError(t, err)
	require.Contains(t, out, "app", "ps should show the app service after upgrade")
}
