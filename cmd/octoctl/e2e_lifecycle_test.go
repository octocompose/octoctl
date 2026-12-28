package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/octocompose/octoctl/internal/shared"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/operator"
	"github.com/octocompose/octoctl/internal/testutil"
)

// serveDeployment pins the lifecycle-repo fixture's v1.0.0 at target: a chart
// that serves http on v1.0.0, does not on v1.1.0, and probes http on both.
// extraLifecycle is a YAML fragment appended to the deployment's x-octocompose
// block, indented to sit beside charts and octoctl.
func serveDeployment(t *testing.T, target string, extraLifecycle string) (deployDir string) {
	t.Helper()

	repoDir, _, _ := testutil.SignedChartsRepo(t, "lifecycle-repo")
	rev := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")
	signersHash := testutil.SigningHash(t, repoDir, rev)

	deployDir = t.TempDir()
	compose := `
name: octoctl-e2e-serve
x-octocompose:
  charts:
    - chart: github.com/octocompose/charts/apps/serve` + extraLifecycle + `
  octoctl:
    repos:
      rewrite:
        github.com/octocompose/charts: ` + repoDir + `
`
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(compose), 0o600))
	require.NoError(t, shared.WriteSourcePin(deployDir, "github.com/octocompose/charts", shared.SourcePin{
		URL:         "https://github.com/octocompose/charts.git",
		Branch:      "main",
		Revision:    rev,
		SignersHash: octogit.Hash(signersHash),
	}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, target, "github.com/octocompose/charts", "apps/serve", shared.Version{
		Semver:   "v1.0.0",
		Revision: 1,
	}))

	// upgrade verifies and commits the deployment repository, so the
	// hand-assembled directory must become a signed git repo first.
	testutil.DeploymentRepo(t, deployDir)

	return deployDir
}

// TestE2ELifecycleProbeCatchesABrokenUpgrade drives the fixture end to end: the
// probe passes on the version that serves http, the upgrade to the version that
// does not still lands, and its post-upgrade probe fails and names itself.
func TestE2ELifecycleProbeCatchesABrokenUpgrade(t *testing.T) {
	skipE2E(t)

	for _, op := range e2eOperators(t) {
		t.Run(op.Name(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()

			target := "default@" + op.Name()
			deployDir := serveDeployment(t, target, "")

			runCLI := func(args ...string) (string, error) {
				var out, errBuf bytes.Buffer
				eng := octo.NewEngine(deployDir, args)
				eng.GlobalConfigPath = ""
				eng.Out = &out
				eng.Err = &errBuf
				err := run(ctx, eng)
				if err != nil && errBuf.Len() > 0 {
					t.Logf("stderr: %s", errBuf.String())
				}

				return out.String(), err
			}

			// runPhase renders the live build and runs one phase of it, which is
			// what an install or delete caller would do.
			runPhase := func(phase string) error {
				eng := octo.NewEngine(deployDir, nil)
				eng.GlobalConfigPath = ""
				eng.RenderFunc = engineRender
				res, err := eng.Render(ctx, target)
				require.NoError(t, err)

				op, err := operator.NewOperator(op.Name(), eng)
				require.NoError(t, err)

				return eng.RunPhase(ctx, target, op, res, phase, octo.RunPhaseOptions{})
			}

			_, err := runCLI("--operator", op.Name(), "up", "-d")
			require.NoError(t, err)

			// Deferred after the cancel above, so the teardown runs before the
			// context it needs is gone.
			defer func() {
				out, downErr := runCLI("--operator", op.Name(), "down", "-v")
				if downErr != nil {
					t.Logf("teardown down failed: %v (%s)", downErr, out)
				}
			}()

			// v1.0.0 serves http, so the probe the chart wants passes.
			require.NoError(t, runPhase("post-upgrade"))

			// v1.1.0 boots the same image without an http server. The upgrade
			// lands - the stack is the new one - and the probe notices.
			out, err := runCLI("--operator", op.Name(), "octo", "upgrade", "--cache-dir", t.TempDir())
			require.Error(t, err)
			require.Contains(t, err.Error(), "post-upgrade step serve/probe")
			require.Contains(t, err.Error(), "post-upgrade-1")
			require.Contains(t, err.Error(), "the upgrade itself completed")
			require.Contains(t, out, "upgraded "+target+" to v1.1.0/r1")

			gotVer, err := shared.ReadTargetVersion(deployDir, target, "github.com/octocompose/charts", "apps/serve")
			require.NoError(t, err)
			require.Equal(t, "v1.1.0/r1", gotVer.String(), "a failing post-upgrade step rolls nothing back")

			// The same probe, on the live build, still fails: the chart is
			// broken, not the phase.
			phaseErr := runPhase("post-upgrade")
			require.Error(t, phaseErr)
			require.Contains(t, phaseErr.Error(), "post-upgrade step serve/probe")
			require.True(t, strings.Contains(phaseErr.Error(), "post-upgrade.yaml"), phaseErr.Error())
		})
	}
}

// TestE2ELifecycleTestPhase drives `octo test` end to end: the deployment's
// own test step curls the chart's published port, passes while the stack is
// up, and the command refuses once the project is down.
func TestE2ELifecycleTestPhase(t *testing.T) {
	skipE2E(t)

	for _, op := range e2eOperators(t) {
		t.Run(op.Name(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()

			target := "default@" + op.Name()
			deployDir := serveDeployment(t, target, `
  lifecycle:
    steps:
      http:
        image:   docker.io/library/busybox:1.36
        volumes: []
        command: ["wget", "-q", "-O", "/dev/null", "http://app:8080/"]
    run:
      test: ["http"]`)

			runCLI := func(args ...string) (string, error) {
				var out, errBuf bytes.Buffer
				eng := octo.NewEngine(deployDir, args)
				eng.GlobalConfigPath = ""
				eng.Out = &out
				eng.Err = &errBuf
				err := run(ctx, eng)
				if err != nil && errBuf.Len() > 0 {
					t.Logf("stderr: %s", errBuf.String())
				}

				return out.String(), err
			}

			_, err := runCLI("--operator", op.Name(), "up", "-d")
			require.NoError(t, err)

			// Deferred after the cancel above, so the teardown runs before the
			// context it needs is gone. Tolerates the project already being
			// down from the refusal check below.
			defer func() {
				out, downErr := runCLI("--operator", op.Name(), "down", "-v")
				if downErr != nil {
					t.Logf("teardown down failed: %v (%s)", downErr, out)
				}
			}()

			// The stack is up and serving, so the test phase passes.
			out, err := runCLI("octo", "test", "--target", target)
			require.NoError(t, err)
			require.Contains(t, out, "ok http")

			// Once the project is down, octo test refuses with exit 2 rather
			// than starting the stack to answer a different question.
			_, err = runCLI("--operator", op.Name(), "down", "-v")
			require.NoError(t, err)

			_, err = runCLI("octo", "test", "--target", target)
			var coder cli.ExitCoder
			require.ErrorAs(t, err, &coder)
			require.Equal(t, 2, coder.ExitCode())
		})
	}
}
