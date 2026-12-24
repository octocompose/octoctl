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

// EnvChartsDir points the immich e2e upgrade test at a local charts checkout.
// Relative values resolve against the octoctl checkout root (testutil.RepoRoot),
// so ../charts is the sibling charts repo. When set, the test copies charts
// from this directory, signs them with a test key, and rewrites the chart repo
// to the local copy. When unset, the test skips: a self-contained e2e test
// cannot run against a remote vanity host because the upgrade command requires
// a source pin keyed by the canonical repo, which is only known after vanity
// resolution.
const EnvChartsDir = "OCTOCOMPOSE_TEST_CHARTS_DIR"

// The .git suffix on v1 delimits the repo (octocompose.dev/v1) from the
// subpath (apps/immich): ParseRef treats a .git-suffixed segment as the repo
// boundary, which is the standard escape hatch for hosts whose repo path is
// shorter than the default three segments. Without it, ParseRef would split
// octocompose.dev/v1/apps/immich as repo=octocompose.dev/v1/apps and
// subpath=immich, breaking both the clone URL and the chart path.
const (
	immichChartRef = "octocompose.dev/v1.git/apps/immich"
	immichRepo     = "octocompose.dev/v1"
	immichSubpath  = "apps/immich"
)

// setupImmichChartsRepo copies the charts repository from dir into a
// temporary git repo with test SSH signing, and commits the current tree.
// It returns the repo directory and the HEAD revision. The CUE module name
// inside the copied tree (github.com/octocompose/charts) is independent of
// the chart ref used in the deployment; imports resolve through
// cue.mod/module.cue.
func setupImmichChartsRepo(t *testing.T, src string) (repoDir string, headRev string) {
	t.Helper()

	// A relative src resolves against the module root (testutil.RepoRoot),
	// not the package dir go test runs in.
	if !filepath.IsAbs(src) {
		src = filepath.Join(testutil.RepoRoot(t), src)
	}
	immichDir := filepath.Join(src, immichSubpath)
	_, err := os.Stat(immichDir)
	require.NoError(t, err, "immich chart not found at %s", immichDir)

	repoDir = t.TempDir()
	copyChartsDir(t, src, repoDir)

	privPath, pubLine := testutil.GenSSHKeyPair(t, t.TempDir(), "maint")
	for _, role := range []string{"maintainer", "signer"} {
		testutil.WriteSigningKey(t, repoDir, role, pubLine)
	}

	testutil.RunGit(t, repoDir, "init", "-b", "main")
	testutil.RunGit(t, repoDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, repoDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, repoDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, repoDir, "config", "user.signingkey", privPath)
	testutil.RunGit(t, repoDir, "add", "-A")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "chore: snapshot charts for e2e")

	headRev = testutil.RunGit(t, repoDir, "rev-parse", "HEAD")
	return repoDir, headRev
}

// TestE2EImmichUpgrade drives a real immich deployment from v3.4.2/r1 to the
// latest available chart version on every configured Compose engine.
//
// Set OCTOCOMPOSE_TEST_CHARTS_DIR to a local charts checkout (for example
// ../charts, relative to the octoctl checkout root) to run the test. Without
// it the test skips: remote vanity resolution cannot work in a self-contained
// test because the source pin must be keyed by the canonical repo, known only
// after resolution.
//
// This is a heavy test: immich starts postgres, redis, and several immich
// services, and the v4.0.1 chart carries a when-gated pre-upgrade migration
// step that pulls a postgres upgrade image. It runs only under `just test-e2e`.
func TestE2EImmichUpgrade(t *testing.T) {
	skipE2E(t)

	chartsDir := os.Getenv(EnvChartsDir)
	if chartsDir == "" {
		t.Skip("set " + EnvChartsDir + " to a local charts checkout (e.g. ../charts)")
	}

	for _, op := range e2eOperators(t) {
		t.Run(op.Name(), func(t *testing.T) {
			if op.Name() == "podman" {
				ensurePodmanSocket(t)
			}
			testE2EImmichUpgrade(t, op, chartsDir)
		})
	}
}

func testE2EImmichUpgrade(t *testing.T, op octo.Operator, chartsDir string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	target := "default@" + op.Name()

	repoDir, headRev := setupImmichChartsRepo(t, chartsDir)

	// List the available immich versions so the test can assert the upgrade
	// actually moved to a newer one.
	available, err := shared.DiscoverVersionsAt(ctx, repoDir, headRev, immichSubpath)
	require.NoError(t, err)
	require.NotEmpty(t, available, "no immich chart versions found in %s", repoDir)
	t.Logf("available immich versions: %v", available)

	deployDir := t.TempDir()
	compose := `
name: octoctl-e2e-immich
x-octocompose:
  charts:
    - chart: ` + immichChartRef + `
  octoctl:
    repos:
      rewrite:
        ` + immichRepo + `: ` + repoDir + `
`
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(compose), 0o600))
	require.NoError(t, shared.WriteSourcePin(deployDir, immichRepo, shared.SourcePin{
		URL:         "https://" + immichRepo + ".git",
		Branch:      "main",
		Revision:    headRev,
		SignersHash: octogit.Hash(testutil.SigningHash(t, repoDir, headRev)),
	}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, target, immichRepo, immichSubpath, shared.Version{
		Semver:   "v3.4.2",
		Revision: 1,
	}))

	// The chart declares the db_password secret; the deployment must provide
	// the file before up resolves it. Plaintext stays out of git via the
	// deployment's default .gitignore.
	secretPath := filepath.Join(deployDir, "octocompose", "secrets", "db_password")
	require.NoError(t, os.MkdirAll(filepath.Dir(secretPath), 0o750))
	require.NoError(t, os.WriteFile(secretPath, []byte("0123456789abcdef0123456789abcdef"), 0o600))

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
			// (e.g. major-upgrade.sh) lands in stdout, the exec error in stderr.
			t.Logf("command %v failed\nstdout: %s\nstderr: %s", args, out.String(), errBuf.String())
		}
		return out.String(), err
	}

	// Bring up the initial v3.4.2 deployment.
	_, err = runCLI("up", "-d")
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

	gotVer, err := shared.ReadTargetVersion(deployDir, target, immichRepo, immichSubpath)
	require.NoError(t, err)
	require.Equal(t, "v3.4.2/r1", gotVer.String(), "initial pin must be v3.4.2/r1")

	// Dry-run first: the plan must show at least one step beyond v3.4.2/r1.
	out, err := runCLI("octo", "upgrade", "--dry-run", "--cache-dir", t.TempDir())
	require.NoError(t, err)
	require.Contains(t, out, "upgrade plan", "dry-run should print the upgrade plan")
	t.Logf("dry-run plan: %s", out)

	// Real upgrade to latest.
	out, err = runCLI("octo", "upgrade", "--cache-dir", t.TempDir())
	require.NoError(t, err)
	t.Logf("upgrade output: %s", out)

	// The pin must have moved to a version newer than v3.4.2/r1.
	gotVer, err = shared.ReadTargetVersion(deployDir, target, immichRepo, immichSubpath)
	require.NoError(t, err)
	require.NotEqual(t, "v3.4.2/r1", gotVer.String(), "upgrade should have moved past v3.4.2/r1")
	require.Equal(t, available[len(available)-1].String(), gotVer.String(),
		"upgrade should land on the latest available version")
	t.Logf("upgraded %s -> %s", target, gotVer.String())

	// The stack must be running after the upgrade.
	out, err = runCLI("ps")
	require.NoError(t, err)
	require.Contains(t, out, "immich", "ps should show immich services after upgrade")
}

// copyChartsDir recursively copies src into dst, skipping what the charts
// repo's .gitignore excludes (.git, .direnv, __pycache__, .env): tooling
// caches and local secrets stay out of the snapshot, and .direnv holds
// symlinks into the nix store that a plain file copy cannot read.
func copyChartsDir(t *testing.T, src string, dst string) {
	t.Helper()

	skipDirs := map[string]bool{".git": true, ".direnv": true, "__pycache__": true}
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if d.IsDir() && skipDirs[d.Name()] {
			return filepath.SkipDir
		}
		if d.Name() == ".env" {
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		data, err := os.ReadFile(p) //nolint:gosec // test fixture copy from trusted tree
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
	require.NoError(t, err)
}
