package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/testutil"
	"github.com/octocompose/octoctl/internal/trust"
)

func writeDemoChartVersion(t *testing.T, repoDir string, ver string, imageTag string, extraConfig string, initHooks string) {
	t.Helper()
	dir := filepath.Join(repoDir, "apps", "demo", filepath.FromSlash(ver))
	require.NoError(t, os.MkdirAll(dir, 0o750))

	require.NoError(t, os.WriteFile(filepath.Join(dir, "chart.cue"), []byte(`package demo
meta: {
	name: "demo"
	appVersion: "`+imageTag+`"
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.cue"), []byte(`package demo
values: {
	host: string
`+extraConfig+`
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "services.cue"), []byte(`package demo
services: web: {
	image: *"docker.io/example/demo:`+imageTag+`" | string
	environment: HOST: values.host
`+initHooks+`
}
`), 0o600))
}

func TestOctoUpgradeSteppedWithHooksTrustRotationAndPreflightAbort(t *testing.T) {
	keysDir := t.TempDir()
	alicePriv, alicePub := testutil.GenSSHKeyPair(t, keysDir, "alice")
	bobPriv, bobPub := testutil.GenSSHKeyPair(t, keysDir, "bob")

	mirrorDir := t.TempDir()
	testutil.RunGit(t, mirrorDir, "init", "-b", "main")
	testutil.RunGit(t, mirrorDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, mirrorDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, mirrorDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, mirrorDir, "config", "user.signingkey", alicePriv)

	require.NoError(t, os.MkdirAll(filepath.Join(mirrorDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, "cue.mod", "module.cue"),
		[]byte("module: \"github.com/octocompose/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	require.NoError(t, trust.WriteSigner(filepath.Join(mirrorDir, "signers"), "alice/key1.pub", alicePub))

	// Commit 1: v1.0.0/r1 signed by Alice.
	writeDemoChartVersion(t, mirrorDir, "v1.0.0/r1", "1.0.0", "", "")
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v1.0.0/r1")
	rev1 := testutil.RunGit(t, mirrorDir, "rev-parse", "HEAD")

	// Set up deployment pinned to rev1 + v1.0.0/r1 with Alice trusted.
	deployDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: demo-stack
x-octocompose:
  chart: github.com/octocompose/charts/apps/demo
  octoctl:
    repos:
      rewrite:
        github.com/octocompose/charts: `+mirrorDir+`
  values:
    host: demo.example.com
`), 0o600))
	require.NoError(t, git.WriteSourcePin(deployDir, "github.com/octocompose/charts", git.SourcePin{
		URL:      "https://github.com/octocompose/charts.git",
		Branch:   "main",
		Revision: rev1,
	}))
	require.NoError(t, git.WriteTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo", git.Version{
		Semver:   "v1.0.0",
		Revision: 1,
	}))
	require.NoError(t, trust.WriteSigner(trust.SignersDir(deployDir, "github.com/octocompose/charts"), "alice/key1.pub", alicePub))

	// Commit 2: v1.2.0/r1 (signed by Alice) with upgrade hook + install-only hook.
	writeDemoChartVersion(t, mirrorDir, "v1.2.0/r1", "1.2.0", "", `
	"x-octocompose": init: [
		{ tool: "exec", args: ["migrate-v1"], on: "upgrade" },
		{ tool: "exec", args: ["install-only"], on: "install" },
	]
`)
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v1.2.0/r1")

	// Commit 3: Alice adds Bob to signers/ (signed by Alice).
	require.NoError(t, trust.WriteSigner(filepath.Join(mirrorDir, "signers"), "bob/key1.pub", bobPub))
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "add signer bob")

	// Commit 4: Bob revokes Alice and publishes v2.0.0/r1 with upgrade hook (signed by Bob).
	testutil.RunGit(t, mirrorDir, "config", "user.signingkey", bobPriv)
	require.NoError(t, trust.WriteRevocation(filepath.Join(mirrorDir, "signers"), "alice/key1.pub", time.Now().UTC(), "rotated"))
	writeDemoChartVersion(t, mirrorDir, "v2.0.0/r1", "2.0.0", "", `
	"x-octocompose": init: [
		{ tool: "exec", args: ["migrate-v2"], on: "upgrade" },
	]
`)
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v2.0.0/r1")
	revFinal := testutil.RunGit(t, mirrorDir, "rev-parse", "HEAD")

	// Fake incus-compose logging every invocation and rendered image tag.
	binDir := t.TempDir()
	callLog := filepath.Join(deployDir, "engine.log")
	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
img=""
if [ "$1" = "-f" ] && [ -f "$2" ]; then
  img=$(grep 'image:' "$2" | head -n 1 | tr -d ' ')
fi
printf '%s | %s\n' "$*" "$img" >> "`+callLog+`"
`)
	path, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+path)
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	cacheDir := t.TempDir()

	runUpgradeCmd := func(args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(deployDir, append([]string{"octo", "upgrade", "--cache-dir", cacheDir}, args...))
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), err
	}

	// 1. Dry-run prints stepped plan without touching containers or pins.
	out, err := runUpgradeCmd("--dry-run")
	require.NoError(t, err)
	require.Equal(t, "upgrade plan (default@incus): v1.0.0/r1 -> v1.2.0/r1 -> v2.0.0/r1\n", out)
	require.NoFileExists(t, callLog)

	// 2. Real upgrade executes v1.2.0/r1 (migrate-v1 -> up) then v2.0.0/r1 (migrate-v2 -> up).
	out, err = runUpgradeCmd()
	require.NoError(t, err)
	require.Contains(t, out, "upgraded default@incus to v1.2.0/r1")
	require.Contains(t, out, "upgraded default@incus to v2.0.0/r1")

	logBytes, err := os.ReadFile(callLog)
	require.NoError(t, err)
	logStr := string(logBytes)
	require.NotContains(t, logStr, "install-only")

	lines := strings.Split(strings.TrimSpace(logStr), "\n")
	require.Len(t, lines, 4)
	require.Contains(t, lines[0], "exec web migrate-v1")
	require.Contains(t, lines[0], "image:docker.io/example/demo:1.2.0")
	require.Contains(t, lines[1], "up -d --remove-orphans")
	require.Contains(t, lines[1], "image:docker.io/example/demo:1.2.0")
	require.Contains(t, lines[2], "exec web migrate-v2")
	require.Contains(t, lines[2], "image:docker.io/example/demo:2.0.0")
	require.Contains(t, lines[3], "up -d --remove-orphans")
	require.Contains(t, lines[3], "image:docker.io/example/demo:2.0.0")

	// Verify pins and rotated signers persisted on disk.
	gotPin, err := git.ReadSourcePin(deployDir, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, revFinal, gotPin.Revision)
	require.Len(t, gotPin.SignersHash, 40)

	gotVer, err := git.ReadTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v2.0.0/r1", gotVer.String())

	gotSigners, err := trust.LoadSigners(trust.SignersDir(deployDir, "github.com/octocompose/charts"))
	require.NoError(t, err)
	require.Len(t, gotSigners, 2)
	require.Equal(t, "alice/key1.pub", gotSigners[0].Name)
	require.True(t, gotSigners[0].Revoked())
	require.Equal(t, "bob/key1.pub", gotSigners[1].Name)
	require.False(t, gotSigners[1].Revoked())

	// Re-running upgrade is a clean no-op.
	out, err = runUpgradeCmd()
	require.NoError(t, err)
	require.Contains(t, out, "already up to date")

	// 3. Preflight abort: publish v2.1.0/r1 (valid) and v3.0.0/r1 (requires unset value).
	// Upgrade MUST abort at preflight before running v2.1.0/r1!
	writeDemoChartVersion(t, mirrorDir, "v2.1.0/r1", "2.1.0", "", "")
	writeDemoChartVersion(t, mirrorDir, "v3.0.0/r1", "3.0.0", "\trequired_v3_field: string", "")
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v2.1.0 and breaking v3.0.0")

	_, err = runUpgradeCmd()
	require.Error(t, err)
	require.Contains(t, err.Error(), "preflight render failed at step v3.0.0/r1")

	// Engine call log is untouched (still 4 lines) and version pin remains at v2.0.0/r1.
	logAfter, err := os.ReadFile(callLog)
	require.NoError(t, err)
	require.Equal(t, logStr, string(logAfter))
	stillVer, err := git.ReadTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v2.0.0/r1", stillVer.String())
}

func TestOctoUpgradeFirstStepFailureRollsBackSourceAndSigners(t *testing.T) {
	keysDir := t.TempDir()
	alicePriv, alicePub := testutil.GenSSHKeyPair(t, keysDir, "alice")
	bobPriv, bobPub := testutil.GenSSHKeyPair(t, keysDir, "bob")

	mirrorDir := t.TempDir()
	testutil.RunGit(t, mirrorDir, "init", "-b", "main")
	testutil.RunGit(t, mirrorDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, mirrorDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, mirrorDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, mirrorDir, "config", "user.signingkey", alicePriv)

	require.NoError(t, os.MkdirAll(filepath.Join(mirrorDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, "cue.mod", "module.cue"),
		[]byte("module: \"github.com/octocompose/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	require.NoError(t, trust.WriteSigner(filepath.Join(mirrorDir, "signers"), "alice/key1.pub", alicePub))

	writeDemoChartVersion(t, mirrorDir, "v1.0.0/r1", "1.0.0", "", "")
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v1.0.0/r1")
	rev1 := testutil.RunGit(t, mirrorDir, "rev-parse", "HEAD")

	// Rotate signers: Alice adds Bob, Bob revokes Alice and publishes v1.1.0/r1.
	require.NoError(t, trust.WriteSigner(filepath.Join(mirrorDir, "signers"), "bob/key1.pub", bobPub))
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "add signer bob")

	testutil.RunGit(t, mirrorDir, "config", "user.signingkey", bobPriv)
	require.NoError(t, trust.WriteRevocation(filepath.Join(mirrorDir, "signers"), "alice/key1.pub", time.Now().UTC(), "rotated"))
	writeDemoChartVersion(t, mirrorDir, "v1.1.0/r1", "1.1.0", "", "")
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v1.1.0/r1")

	deployDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: demo-stack
x-octocompose:
  chart: github.com/octocompose/charts/apps/demo
  octoctl:
    repos:
      rewrite:
        github.com/octocompose/charts: `+mirrorDir+`
  values:
    host: demo.example.com
`), 0o600))
	require.NoError(t, git.WriteSourcePin(deployDir, "github.com/octocompose/charts", git.SourcePin{
		URL:      "https://github.com/octocompose/charts.git",
		Branch:   "main",
		Revision: rev1,
	}))
	require.NoError(t, git.WriteTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo", git.Version{
		Semver:   "v1.0.0",
		Revision: 1,
	}))
	require.NoError(t, trust.WriteSigner(trust.SignersDir(deployDir, "github.com/octocompose/charts"), "alice/key1.pub", alicePub))

	// Fake incus-compose fails on `up` so step 1 fails.
	binDir := t.TempDir()
	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
echo "simulated engine failure" >&2
exit 1
`)
	path, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+path)
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(deployDir, []string{"octo", "upgrade", "--cache-dir", t.TempDir()})
	eng.GlobalConfigPath = ""
	eng.Out = &out
	eng.Err = &errBuf

	err := run(context.Background(), eng)
	require.Error(t, err)
	require.Contains(t, err.Error(), "upgrade step v1.1.0/r1 failed (target remains at v1.0.0/r1)")

	// Target version, source pin, AND signers must all be rolled back to pre-upgrade state.
	gotVer, err := git.ReadTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", gotVer.String())

	gotPin, err := git.ReadSourcePin(deployDir, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, rev1, gotPin.Revision)
	require.Empty(t, gotPin.SignersHash)

	gotSigners, err := trust.LoadSigners(trust.SignersDir(deployDir, "github.com/octocompose/charts"))
	require.NoError(t, err)
	require.Len(t, gotSigners, 1)
	require.Equal(t, "alice/key1.pub", gotSigners[0].Name)
}
