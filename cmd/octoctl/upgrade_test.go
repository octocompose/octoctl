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

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/testutil"
)

func writeDemoChartVersion(t *testing.T, repoDir string, ver string, imageTag string, extraConfig string, extraServices string) {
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
`+extraServices+`
}
`), 0o600))
}

func TestOctoUpgradeSteppedWithTrustRotationAndPreflightAbort(t *testing.T) {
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
	testutil.WriteSigningKey(t, mirrorDir, "maintainer", alicePub)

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
  charts:
    - chart: github.com/octocompose/charts/apps/demo
      values:
        host: demo.example.com
  octoctl:
    repos:
      rewrite:
        github.com/octocompose/charts: `+mirrorDir+`
`), 0o600))
	require.NoError(t, shared.WriteSourcePin(deployDir, "github.com/octocompose/charts", shared.SourcePin{
		URL:         "https://github.com/octocompose/charts.git",
		Branch:      "main",
		Revision:    rev1,
		SignersHash: octogit.Hash(testutil.SigningHash(t, mirrorDir, rev1)),
	}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo", shared.Version{
		Semver:   "v1.0.0",
		Revision: 1,
	}))

	// Commit 2: v1.2.0/r1 (signed by Alice).
	writeDemoChartVersion(t, mirrorDir, "v1.2.0/r1", "1.2.0", "", "")
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v1.2.0/r1")

	// Commit 3: Alice adds Bob to signers/ (signed by Alice).
	testutil.WriteSigningKey(t, mirrorDir, "maintainer", bobPub)
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "add signer bob")

	// Commit 4: Bob revokes Alice and publishes v2.0.0/r1 (signed by Bob).
	testutil.RunGit(t, mirrorDir, "config", "user.signingkey", bobPriv)
	testutil.RevokeKey(t, mirrorDir, testutil.PubKeyFingerprint(t, alicePub), time.Now().UTC(), "rotated")
	writeDemoChartVersion(t, mirrorDir, "v2.0.0/r1", "2.0.0", "", "")
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v2.0.0/r1")
	revFinal := testutil.RunGit(t, mirrorDir, "rev-parse", "HEAD")

	// Fake incus-compose logging every invocation and rendered image tag.
	testutil.DeploymentRepo(t, deployDir)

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

	// 2. Real upgrade deploys v1.2.0/r1 then v2.0.0/r1, one apply up per step,
	// then a down+up bounce from the live build.
	out, err = runUpgradeCmd()
	require.NoError(t, err)
	require.Contains(t, out, "upgraded default@incus to v1.2.0/r1")
	require.Contains(t, out, "upgraded default@incus to v2.0.0/r1")

	logBytes, err := os.ReadFile(callLog)
	require.NoError(t, err)
	logStr := string(logBytes)

	lines := strings.Split(strings.TrimSpace(logStr), "\n")
	require.Len(t, lines, 5)
	require.Contains(t, lines[0], "backup create --name default@incus-")
	require.Contains(t, lines[1], "up -d --remove-orphans")
	require.Contains(t, lines[1], "image:docker.io/example/demo:1.2.0")
	require.Contains(t, lines[2], "up -d --remove-orphans")
	require.Contains(t, lines[2], "image:docker.io/example/demo:2.0.0")
	require.Contains(t, lines[3], " down")
	require.Contains(t, lines[4], "up -d --remove-orphans")
	require.NotContains(t, lines[3], ".new")
	require.NotContains(t, lines[4], ".new")

	// Verify pins and rotated signers persisted on disk.
	gotPin, err := shared.ReadSourcePin(deployDir, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, revFinal, gotPin.Revision)
	require.Len(t, gotPin.SignersHash, 40)

	gotVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v2.0.0/r1", gotVer.String())

	// Verify keys via octogit from the repo.
	cfg := octogit.Config{Dir: mirrorDir}
	keys, err := octogit.LoadKeys(t.Context(), cfg, "HEAD")
	require.NoError(t, err)
	require.Len(t, keys, 2)
	byFingerprint := map[string]octogit.Key{}
	for _, k := range keys {
		byFingerprint[k.Fingerprint] = k
	}
	aliceKey := byFingerprint[testutil.PubKeyFingerprint(t, alicePub)]
	bobKey := byFingerprint[testutil.PubKeyFingerprint(t, bobPub)]
	require.True(t, aliceKey.Revoked(time.Now()))
	require.False(t, bobKey.Revoked(time.Now()))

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

	// Engine call log is untouched (still 2 lines) and version pin remains at v2.0.0/r1.
	logAfter, err := os.ReadFile(callLog)
	require.NoError(t, err)
	require.Equal(t, logStr, string(logAfter))
	stillVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v2.0.0/r1", stillVer.String())
}

func TestOctoUpgradeChartDeclaringInitFailsAtPreflight(t *testing.T) {
	keysDir := t.TempDir()
	alicePriv, alicePub := testutil.GenSSHKeyPair(t, keysDir, "alice")

	mirrorDir := t.TempDir()
	testutil.RunGit(t, mirrorDir, "init", "-b", "main")
	testutil.RunGit(t, mirrorDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, mirrorDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, mirrorDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, mirrorDir, "config", "user.signingkey", alicePriv)

	require.NoError(t, os.MkdirAll(filepath.Join(mirrorDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, "cue.mod", "module.cue"),
		[]byte("module: \"github.com/octocompose/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	testutil.WriteSigningKey(t, mirrorDir, "maintainer", alicePub)

	writeDemoChartVersion(t, mirrorDir, "v1.0.0/r1", "1.0.0", "", "")
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v1.0.0/r1")
	rev1 := testutil.RunGit(t, mirrorDir, "rev-parse", "HEAD")

	// v1.1.0/r1 declares x-octocompose.init, which the schema rejects.
	writeDemoChartVersion(t, mirrorDir, "v1.1.0/r1", "1.1.0", "", `
	"x-octocompose": init: [
		{ tool: "exec", args: ["migrate"], on: "upgrade" },
	]
`)
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v1.1.0/r1 with init")

	deployDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: demo-stack
x-octocompose:
  charts:
    - chart: github.com/octocompose/charts/apps/demo
      values:
        host: demo.example.com
  octoctl:
    repos:
      rewrite:
        github.com/octocompose/charts: `+mirrorDir+`
`), 0o600))
	require.NoError(t, shared.WriteSourcePin(deployDir, "github.com/octocompose/charts", shared.SourcePin{
		URL:         "https://github.com/octocompose/charts.git",
		Branch:      "main",
		Revision:    rev1,
		SignersHash: octogit.Hash(testutil.SigningHash(t, mirrorDir, rev1)),
	}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo", shared.Version{
		Semver:   "v1.0.0",
		Revision: 1,
	}))

	// Fake incus-compose logging every invocation.
	binDir := t.TempDir()
	callLog := filepath.Join(deployDir, "engine.log")
	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
printf '%s\n' "$*" >> "`+callLog+`"
`)
	path, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+path)
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	_, err := runUpgrade(t, deployDir, t.TempDir())
	require.Error(t, err)
	require.Contains(t, err.Error(), "preflight render failed at step v1.1.0/r1")

	// Preflight aborts before any write: no pin moved, no engine call.
	require.NoFileExists(t, callLog)
	gotVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", gotVer.String())
	gotPin, err := shared.ReadSourcePin(deployDir, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, rev1, gotPin.Revision)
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
	testutil.WriteSigningKey(t, mirrorDir, "maintainer", alicePub)

	writeDemoChartVersion(t, mirrorDir, "v1.0.0/r1", "1.0.0", "", "")
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v1.0.0/r1")
	rev1 := testutil.RunGit(t, mirrorDir, "rev-parse", "HEAD")

	// Rotate signers: Alice adds Bob, Bob revokes Alice and publishes v1.1.0/r1.
	testutil.WriteSigningKey(t, mirrorDir, "maintainer", bobPub)
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "add signer bob")

	testutil.RunGit(t, mirrorDir, "config", "user.signingkey", bobPriv)
	testutil.RevokeKey(t, mirrorDir, testutil.PubKeyFingerprint(t, alicePub), time.Now().UTC(), "rotated")
	writeDemoChartVersion(t, mirrorDir, "v1.1.0/r1", "1.1.0", "", "")
	testutil.RunGit(t, mirrorDir, "add", "-A")
	testutil.RunGit(t, mirrorDir, "commit", "-S", "-m", "v1.1.0/r1")

	deployDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: demo-stack
x-octocompose:
  charts:
    - chart: github.com/octocompose/charts/apps/demo
      values:
        host: demo.example.com
  octoctl:
    repos:
      rewrite:
        github.com/octocompose/charts: `+mirrorDir+`
`), 0o600))
	require.NoError(t, shared.WriteSourcePin(deployDir, "github.com/octocompose/charts", shared.SourcePin{
		URL:         "https://github.com/octocompose/charts.git",
		Branch:      "main",
		Revision:    rev1,
		SignersHash: octogit.Hash(testutil.SigningHash(t, mirrorDir, rev1)),
	}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo", shared.Version{
		Semver:   "v1.0.0",
		Revision: 1,
	}))

	// Fake incus-compose fails on `up` so step 1 fails.
	testutil.DeploymentRepo(t, deployDir)

	binDir := t.TempDir()
	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
case " $* " in
  *" backup "*|*" stop "*) exit 0 ;;
esac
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

	// Target version and source pin (revision + signing hash) must all be
	// rolled back to pre-upgrade state.
	gotVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "github.com/octocompose/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", gotVer.String())

	gotPin, err := shared.ReadSourcePin(deployDir, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, rev1, gotPin.Revision)
	require.Equal(t, octogit.Hash(testutil.SigningHash(t, mirrorDir, rev1)), gotPin.SignersHash)
}

func setupMultiChartDeployment(t *testing.T, repoDir string) (deployDir string, cacheDir string, callLog string) {
	t.Helper()
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	headRev := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

	deployDir = t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: multi-stack
x-octocompose:
  charts:
    - chart: example.com/team/charts/apps/demo
      values:
        public_uri: https://demo.example.com
    - chart: example.com/team/charts/apps/second
      values:
        prefix: second_
  octoctl:
    repos:
      rewrite:
        example.com/team/charts: `+repoDir+`
`), 0o600))
	require.NoError(t, shared.WriteSourcePin(deployDir, "example.com/team/charts", shared.SourcePin{
		URL:         "https://example.com/team/charts.git",
		Branch:      "main",
		Revision:    headRev,
		SignersHash: octogit.Hash(testutil.SigningHash(t, repoDir, headRev)),
	}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo",
		shared.Version{Semver: "v1.0.0", Revision: 1}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/second",
		shared.Version{Semver: "v1.0.0", Revision: 1}))

	cacheDir = t.TempDir()
	callLog = filepath.Join(t.TempDir(), "engine.log")

	binDir := t.TempDir()
	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
img=""
if [ "$1" = "-f" ] && [ -f "$2" ]; then
  img=$(grep -o 'nginx:[^ "]*' "$2" | tr '\n' ',')
fi
if [ -n "$FAIL_ON" ] && grep -q "$FAIL_ON" "$2" 2>/dev/null; then exit 1; fi
printf '%s | %s\n' "$*" "$img" >> "`+callLog+`"
`)
	origPath, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+origPath)
	t.Setenv("FAIL_ON", "")

	testutil.DeploymentRepo(t, deployDir)

	return deployDir, cacheDir, callLog
}

func runUpgrade(t *testing.T, deployDir string, cacheDir string, args ...string) (string, error) {
	t.Helper()
	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(deployDir, append([]string{"octo", "upgrade", "--cache-dir", cacheDir}, args...))
	eng.GlobalConfigPath = ""
	eng.Out = &out
	eng.Err = &errBuf
	err := run(context.Background(), eng)
	return out.String(), err
}

func TestOctoUpgradeMultipleChartsOneRepo(t *testing.T) {
	repoDir, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	deployDir, cacheDir, callLog := setupMultiChartDeployment(t, repoDir)
	headRev := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

	// Dry-run plans both charts; the two apps share one repo sync and one source pin.
	out, err := runUpgrade(t, deployDir, cacheDir, "--dry-run")
	require.NoError(t, err)
	require.Contains(t, out, "upgrade plan (default@incus):")
	require.Contains(t, out, "example.com/team/charts/apps/demo: v1.0.0/r1 -> v1.1.0/r10 -> v2.0.0/r3")
	require.Contains(t, out, "example.com/team/charts/apps/second: v1.0.0/r1 -> v1.1.0/r1")

	// Real upgrade steps both charts in declaration order.
	out, err = runUpgrade(t, deployDir, cacheDir)
	require.NoError(t, err)
	require.Contains(t, out, "upgraded default@incus (example.com/team/charts/apps/demo) to v2.0.0/r3")
	require.Contains(t, out, "upgraded default@incus (example.com/team/charts/apps/second) to v1.1.0/r1")

	demoVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v2.0.0/r3", demoVer.String())
	secondVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/second")
	require.NoError(t, err)
	require.Equal(t, "v1.1.0/r1", secondVer.String())

	pin, err := shared.ReadSourcePin(deployDir, "example.com/team/charts")
	require.NoError(t, err)
	require.Equal(t, headRev, pin.Revision)

	// The engine rendered each chart's exact images across all steps:
	// demo steps v1.1.0/r10 (1.27.10) and v2.0.0/r3 (2.0.0-r3), then second v1.1.0/r1 (1.27.2).
	logBytes, err := os.ReadFile(callLog)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	require.Len(t, lines, 6)
	require.Contains(t, lines[0], "backup create --name default@incus-")
	require.Contains(t, string(logBytes), "nginx:1.27.10")
	require.Contains(t, string(logBytes), "nginx:2.0.0-r3")
	require.Contains(t, string(logBytes), "nginx:1.27.2")

	// The upgrade ends with a down+up bounce from the live build.
	require.Contains(t, lines[4], " down")
	require.Contains(t, lines[5], "up -d --remove-orphans")
	require.NotContains(t, lines[4], ".new")
	require.NotContains(t, lines[5], ".new")

	// --to is rejected when more than one chart is configured.
	_, err = runUpgrade(t, deployDir, cacheDir, "--to", "v2.0.0/r3")
	require.Error(t, err)
	require.Contains(t, err.Error(), "--to applies to a single chart")
}

func TestOctoUpgradeMultiChartFailureRollsBackEverything(t *testing.T) {
	repoDir, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	deployDir, cacheDir, _ := setupMultiChartDeployment(t, repoDir)
	headRev := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")

	// The engine fails only on the second chart's upgraded image.
	t.Setenv("FAIL_ON", "nginx:1.27.2")

	out, err := runUpgrade(t, deployDir, cacheDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "apps/second")
	require.Contains(t, err.Error(), "restored to their pre-upgrade state")
	require.Contains(t, out, "restored to their pre-upgrade state")

	// All-or-nothing: every chart pin, the source pin, and the signers are
	// back to their pre-upgrade state.
	demoVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", demoVer.String())
	secondVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/second")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", secondVer.String())
	pin, err := shared.ReadSourcePin(deployDir, "example.com/team/charts")
	require.NoError(t, err)
	require.Equal(t, headRev, pin.Revision)
	require.Equal(t, octogit.Hash(testutil.SigningHash(t, repoDir, headRev)), pin.SignersHash)
}

func TestOctoUpgradeChartSelector(t *testing.T) {
	repoDir, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	deployDir, cacheDir, _ := setupMultiChartDeployment(t, repoDir)

	// --chart + --to upgrades only the selected chart.
	out, err := runUpgrade(t, deployDir, cacheDir, "--chart", "example.com/team/charts/apps/second", "--to", "v1.1.0/r1")
	require.NoError(t, err)
	require.Contains(t, out, "upgraded default@incus to v1.1.0/r1")
	require.NotContains(t, out, "apps/demo) to")

	secondVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/second")
	require.NoError(t, err)
	require.Equal(t, "v1.1.0/r1", secondVer.String())
	demoVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", demoVer.String())

	// --chart with an unknown ref errors and lists the configured charts.
	_, err = runUpgrade(t, deployDir, cacheDir, "--chart", "example.com/team/charts/apps/nope")
	require.Error(t, err)
	require.Contains(t, err.Error(), "--chart")
	require.Contains(t, err.Error(), "apps/demo")
}

func TestOctoUpgradeMultiChartPreflightAbortTouchesNothing(t *testing.T) {
	repoDir, privPath, _ := testutil.SignedChartsRepo(t, "charts-repo")
	deployDir, cacheDir, callLog := setupMultiChartDeployment(t, repoDir)

	// Add a signed but broken v3.0.0/r1 of apps/second (required value missing).
	broken := filepath.Join(repoDir, "apps", "second", "v3.0.0", "r1")
	require.NoError(t, os.MkdirAll(broken, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(broken, "chart.cue"), []byte("package second\nmeta: {\n\tname: \"second\"\n\tappVersion: \"3.0.0\"\n}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(broken, "config.cue"), []byte("package second\nvalues: {\n\tprefix: *\"second_\" | string\n\trequired_v3: string\n}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(broken, "services.cue"), []byte("package second\nservices: \"\\(values.prefix)web\": image: \"docker.io/library/nginx:1.27.3\"\n"), 0o600))
	testutil.RunGit(t, repoDir, "add", "-A")
	testutil.RunGit(t, repoDir, "-c", "user.signingkey="+privPath, "-c", "user.name=Maintainer", "-c", "user.email=maint@example.com", "commit", "-S", "-m", "second v3.0.0/r1 broken")

	_, err := runUpgrade(t, deployDir, cacheDir, "--dry-run")
	require.Error(t, err)
	require.Contains(t, err.Error(), "preflight render failed")

	// Nothing moved: pins unchanged, no engine calls.
	secondVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/second")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", secondVer.String())
	demoVer, err := shared.ReadTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo")
	require.NoError(t, err)
	require.Equal(t, "v1.0.0/r1", demoVer.String())
	require.NoFileExists(t, callLog)
}

func TestOctoUpgradeMultipleChartsTwoRepos(t *testing.T) {
	repoA, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	repoB, _, _ := testutil.SignedChartsRepo(t, "charts-repo")
	headA := testutil.RunGit(t, repoA, "rev-parse", "HEAD")
	headB := testutil.RunGit(t, repoB, "rev-parse", "HEAD")

	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	deployDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: two-repo-stack
x-octocompose:
  charts:
    - chart: example.com/team/charts/apps/demo
      values:
        public_uri: https://demo.example.com
    - chart: other.example.com/team/charts/apps/second
      values:
        prefix: second_
  octoctl:
    repos:
      rewrite:
        example.com/team/charts: `+repoA+`
        other.example.com/team/charts: `+repoB+`
`), 0o600))
	require.NoError(t, shared.WriteSourcePin(deployDir, "example.com/team/charts", shared.SourcePin{
		URL: "https://example.com/team/charts.git", Branch: "main", Revision: headA,
		SignersHash: octogit.Hash(testutil.SigningHash(t, repoA, headA)),
	}))
	require.NoError(t, shared.WriteSourcePin(deployDir, "other.example.com/team/charts", shared.SourcePin{
		URL: "https://other.example.com/team/charts.git", Branch: "main", Revision: headB,
		SignersHash: octogit.Hash(testutil.SigningHash(t, repoB, headB)),
	}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, "default@incus", "example.com/team/charts", "apps/demo",
		shared.Version{Semver: "v1.0.0", Revision: 1}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, "default@incus", "other.example.com/team/charts", "apps/second",
		shared.Version{Semver: "v1.0.0", Revision: 1}))

	cacheDir := t.TempDir()
	testutil.DeploymentRepo(t, deployDir)

	binDir := t.TempDir()
	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
exit 0
`)
	origPath, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+origPath)

	out, err := runUpgrade(t, deployDir, cacheDir)
	require.NoError(t, err)
	require.Contains(t, out, "upgraded default@incus (example.com/team/charts/apps/demo) to v2.0.0/r3")
	require.Contains(t, out, "upgraded default@incus (other.example.com/team/charts/apps/second) to v1.1.0/r1")

	pinA, err := shared.ReadSourcePin(deployDir, "example.com/team/charts")
	require.NoError(t, err)
	require.Equal(t, headA, pinA.Revision)
	pinB, err := shared.ReadSourcePin(deployDir, "other.example.com/team/charts")
	require.NoError(t, err)
	require.Equal(t, headB, pinB.Revision)
}
