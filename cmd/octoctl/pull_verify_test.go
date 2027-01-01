package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/octocompose/octoctl/internal/shared"

	"github.com/stretchr/testify/require"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/testutil"
)

const testChartsRepo = "example.com/team/charts"

// setupSignedChartsRemote builds a local "remote" charts repo with one SSH-signed
// release commit and returns the repo dir, the maintainer private key path, and
// the maintainer public key line.
func setupSignedChartsRemote(t *testing.T) (string, string, string) {
	t.Helper()

	keysDir := t.TempDir()
	privPath, pubLine := testutil.GenSSHKeyPair(t, keysDir, "maint")

	repoDir := t.TempDir()
	testutil.RunGit(t, repoDir, "init", "-b", "main")
	testutil.RunGit(t, repoDir, "config", "user.name", "Maintainer")
	testutil.RunGit(t, repoDir, "config", "user.email", "maint@example.com")
	testutil.RunGit(t, repoDir, "config", "gpg.format", "ssh")
	testutil.RunGit(t, repoDir, "config", "user.signingkey", privPath)

	require.NoError(t, os.MkdirAll(filepath.Join(repoDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "cue.mod", "module.cue"),
		[]byte("module: \"example.com/team/charts\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	testutil.WriteDualSigningKey(t, repoDir, pubLine)

	commitChartVersion(t, repoDir, "apps", "demo", "v1.0.0", "r1", "1.0.0")
	testutil.RunGit(t, repoDir, "add", "-A")
	testutil.RunGit(t, repoDir, "commit", "-S", "-m", "release demo v1.0.0/r1")

	return repoDir, privPath, pubLine
}

func commitChartVersion(t *testing.T, repoDir string, parts ...string) {
	t.Helper()

	appVersion := parts[len(parts)-1]
	dir := filepath.Join(append([]string{repoDir}, parts[:len(parts)-1]...)...)
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "chart.cue"),
		[]byte("package "+parts[len(parts)-4]+"\nmeta: {name: \""+parts[len(parts)-4]+"\", appVersion: \""+appVersion+"\"}\n"), 0o600))
}

// setupPullDeployment creates a deployment dir pinned to rev of testChartsRepo
// with the signing tree hash pinned and one target version, plus a global
// config rewriting the repo to the local remote. Returns deployDir, cacheDir,
// globalCfg.
func setupPullDeployment(t *testing.T, remoteDir string, rev string) (string, string, string) {
	t.Helper()

	deployDir := t.TempDir()
	require.NoError(t, shared.WriteSourcePin(deployDir, testChartsRepo, shared.SourcePin{
		URL:         "https://" + testChartsRepo + ".git",
		Branch:      "main",
		Revision:    rev,
		SignersHash: octogit.Hash(testutil.SigningHash(t, remoteDir, rev)),
	}))
	require.NoError(t, shared.WriteTargetVersion(deployDir, "default@incus", testChartsRepo, "apps/demo",
		shared.Version{Semver: "v1.0.0", Revision: 1}))

	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      "+testChartsRepo+": "+remoteDir+"\n"), 0o600))

	testutil.DeploymentRepo(t, deployDir)

	return deployDir, t.TempDir(), globalCfg
}

func runOctoCmd(t *testing.T, cwd string, globalCfg string, args ...string) (string, error) {
	t.Helper()

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(cwd, append([]string{"octo"}, args...))
	eng.GlobalConfigPath = globalCfg
	eng.Out = &out
	eng.Err = &errBuf
	err := run(context.Background(), eng)
	return out.String(), err
}

// runOctoPlain is runOctoCmd with plain progress, returning stdout and stderr.
// Verify reports entirely through the progress channel, so its output lands on
// stderr.
func runOctoPlain(t *testing.T, cwd string, globalCfg string, args ...string) (string, string, error) {
	t.Helper()

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(cwd, append([]string{"octo"}, args...))
	eng.GlobalConfigPath = globalCfg
	eng.Out = &out
	eng.Err = &errBuf
	err := run(context.Background(), eng)
	return out.String(), errBuf.String(), err
}

func TestOctoPullAndVerify(t *testing.T) {
	remoteDir, privPath, pubLine := setupSignedChartsRemote(t)
	fp := testutil.PubKeyFingerprint(t, pubLine)
	rev1 := testutil.RunGit(t, remoteDir, "rev-parse", "HEAD")
	deployDir, cacheDir, globalCfg := setupPullDeployment(t, remoteDir, rev1)

	// Pull with nothing new reports up to date and verifies the pinned commit.
	out, err := runOctoCmd(t, deployDir, globalCfg, "pull", "--cache-dir", cacheDir)
	require.NoError(t, err)
	require.Contains(t, out, "up to date at "+rev1[:12])
	require.Contains(t, out, fp)

	// A new signed release commit on the remote advances the pin on pull.
	commitChartVersion(t, remoteDir, "apps", "demo", "v1.1.0", "r1", "1.1.0")
	testutil.RunGit(t, remoteDir, "add", "-A")
	testutil.RunGit(t, remoteDir, "commit", "-S", "-m", "release demo v1.1.0/r1")
	rev2 := testutil.RunGit(t, remoteDir, "rev-parse", "HEAD")

	out, err = runOctoCmd(t, deployDir, globalCfg, "pull", "--cache-dir", cacheDir)
	require.NoError(t, err)
	require.Contains(t, out, "pulled "+rev1[:12]+" -> "+rev2[:12])

	pin, err := shared.ReadSourcePin(deployDir, testChartsRepo)
	require.NoError(t, err)
	require.Equal(t, rev2, pin.Revision)
	require.Equal(t, "main", pin.Branch)

	// The pin advance is a signed commit on the deployment chain.
	log := testutil.RunGit(t, deployDir, "log", "--format=%s")
	require.Contains(t, log, "pull: update "+testChartsRepo+" to "+rev2[:12])
	require.Empty(t, testutil.RunGit(t, deployDir, "status", "--porcelain"))

	// Verify checks the pinned revision signature and the pinned target version path.
	out, err = runOctoCmd(t, deployDir, globalCfg, "verify", "--cache-dir", cacheDir)
	require.NoError(t, err)
	require.Contains(t, out, rev2[:12]+" verified")
	require.Contains(t, out, "default@incus: apps/demo/v1.0.0/r1 present")

	// Standalone: verify an arbitrary repo by --repo, with no deployment pins at all.
	// Whole-repo mode: every commit on every ref, plus tip chart validation.
	standaloneCache := t.TempDir()
	_, errOut, err := runOctoPlain(t, t.TempDir(), globalCfg, "verify", "--progress", "plain", "--repo", testChartsRepo, "--cache-dir", standaloneCache)
	require.NoError(t, err)
	require.Contains(t, errOut, "refs 2 refs verified, 2 active key(s)")
	require.Contains(t, errOut, "tip "+rev2[:12]+" (main) signed by signer/")
	require.Contains(t, errOut, fp)
	require.Contains(t, errOut, "charts 2 valid")

	// Standalone via a local path: --repo resolves absolute and ../ relative
	// forms against the cwd, same verification as the repository name.
	absCache := t.TempDir()
	_, errOut, err = runOctoPlain(t, t.TempDir(), globalCfg, "verify", "--progress", "plain", "--repo", remoteDir, "--cache-dir", absCache)
	require.NoError(t, err)
	require.Contains(t, errOut, "tip "+rev2[:12])
	require.Contains(t, errOut, fp)

	relCwd := t.TempDir()
	relRepo, err := filepath.Rel(relCwd, remoteDir)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(relRepo, "../"), "test layout should reach the repo via ..: %s", relRepo)
	relCache := t.TempDir()
	_, errOut, err = runOctoPlain(t, relCwd, globalCfg, "verify", "--progress", "plain", "--repo", relRepo, "--cache-dir", relCache)
	require.NoError(t, err)
	require.Contains(t, errOut, "tip "+rev2[:12])
	require.Contains(t, errOut, fp)
	require.Contains(t, errOut, "charts 2 valid")

	// Standalone without --repo and without pins asks for --repo.
	_, err = runOctoCmd(t, t.TempDir(), globalCfg, "verify")
	require.Error(t, err)
	require.Contains(t, err.Error(), "--repo")

	// Standalone pull syncs an arbitrary repo into the cache and verifies it.
	pullCache := t.TempDir()
	out, err = runOctoCmd(t, t.TempDir(), globalCfg, "pull", "--repo", testChartsRepo, "--cache-dir", pullCache)
	require.NoError(t, err)
	require.Contains(t, out, "pulled into cache at "+rev2[:12])
	require.Contains(t, out, fp)

	// Standalone pull without --repo and without pins asks for --repo.
	_, err = runOctoCmd(t, t.TempDir(), globalCfg, "pull")
	require.Error(t, err)
	require.Contains(t, err.Error(), "--repo")

	// A commit signed by an untrusted key is rejected during pull.
	attackerPriv, _ := testutil.GenSSHKeyPair(t, t.TempDir(), "attacker")
	testutil.RunGit(t, remoteDir, "config", "user.signingkey", attackerPriv)
	commitChartVersion(t, remoteDir, "apps", "demo", "v9.9.9", "r1", "9.9.9")
	testutil.RunGit(t, remoteDir, "add", "-A")
	testutil.RunGit(t, remoteDir, "commit", "-S", "-m", "malicious release")
	testutil.RunGit(t, remoteDir, "config", "user.signingkey", privPath)

	_, err = runOctoCmd(t, deployDir, globalCfg, "pull", "--cache-dir", cacheDir)
	require.ErrorIs(t, err, octogit.ErrUntrustedSigner)

	// Standalone verify of the same repo now also rejects the untrusted HEAD.
	_, err = runOctoCmd(t, t.TempDir(), globalCfg, "verify", "--repo", testChartsRepo, "--cache-dir", standaloneCache)
	require.ErrorIs(t, err, octogit.ErrUntrustedSigner)

	// Standalone pull rejects it too.
	_, err = runOctoCmd(t, t.TempDir(), globalCfg, "pull", "--repo", testChartsRepo, "--cache-dir", pullCache)
	require.ErrorIs(t, err, octogit.ErrUntrustedSigner)

	// The pin must not have advanced past the rejected commit.
	pin, err = shared.ReadSourcePin(deployDir, testChartsRepo)
	require.NoError(t, err)
	require.Equal(t, rev2, pin.Revision)

	// Verify fails when the pinned revision is missing from the cache.
	emptyCache := t.TempDir()
	_, err = runOctoCmd(t, deployDir, globalCfg, "verify", "--cache-dir", emptyCache)
	require.ErrorIs(t, err, shared.ErrNotFound)
	require.Contains(t, err.Error(), "octo pull")

	// Verify fails when a pinned target version does not exist at the pinned revision.
	require.NoError(t, shared.WriteTargetVersion(deployDir, "default@incus", testChartsRepo, "apps/demo",
		shared.Version{Semver: "v9.9.9", Revision: 1}))
	_, err = runOctoCmd(t, deployDir, globalCfg, "verify", "--cache-dir", cacheDir)
	require.ErrorIs(t, err, shared.ErrNotFound)
	require.Contains(t, err.Error(), "apps/demo")
}

func TestOctoVerifyChecksTheWholeDeploymentHistory(t *testing.T) {
	remoteDir, _, _ := setupSignedChartsRemote(t)
	rev := testutil.RunGit(t, remoteDir, "rev-parse", "HEAD")
	deployDir, cacheDir, globalCfg := setupPullDeployment(t, remoteDir, rev)
	_, err := runOctoCmd(t, deployDir, globalCfg, "pull", "--cache-dir", cacheDir)
	require.NoError(t, err)

	_, errOut, err := runOctoPlain(t, deployDir, globalCfg, "verify", "--progress", "plain", "--cache-dir", cacheDir)
	require.NoError(t, err)
	require.Contains(t, errOut, "deployment")

	testutil.RunGit(t, deployDir, "commit", "--no-gpg-sign", "--allow-empty", "-m", "unsigned")
	bad := testutil.RunGit(t, deployDir, "rev-parse", "HEAD")
	testutil.RunGit(t, deployDir, "commit", "-S", "--allow-empty", "-m", "signed")

	_, err = runOctoCmd(t, deployDir, globalCfg, "verify", "--cache-dir", cacheDir)
	require.ErrorIs(t, err, octogit.ErrUnsignedCommit)
	require.ErrorContains(t, err, bad)

	_, err = runOctoCmd(t, deployDir, globalCfg, "verify", "--repo", testChartsRepo, "--cache-dir", cacheDir)
	require.NoError(t, err, "--repo looks only at the charts")
}

func TestOctoPullHonorsPinURLWithoutRewrite(t *testing.T) {
	remoteDir, _, _ := setupSignedChartsRemote(t)
	rev1 := testutil.RunGit(t, remoteDir, "rev-parse", "HEAD")

	deployDir := t.TempDir()
	require.NoError(t, shared.WriteSourcePin(deployDir, testChartsRepo, shared.SourcePin{
		URL:         "file://" + filepath.ToSlash(remoteDir),
		Branch:      "main",
		Revision:    rev1,
		SignersHash: octogit.Hash(testutil.SigningHash(t, remoteDir, rev1)),
	}))

	testutil.DeploymentRepo(t, deployDir)

	out, err := runOctoCmd(t, deployDir, "", "pull", "--cache-dir", t.TempDir())
	require.NoError(t, err)
	require.Contains(t, out, "up to date at "+rev1[:12])
}

func TestOctoVerifyRepoWholeRepo(t *testing.T) {
	remoteDir, _, _ := setupSignedChartsRemote(t)
	rev1 := testutil.RunGit(t, remoteDir, "rev-parse", "HEAD")

	// A side branch with one extra signed commit and a tag on the first commit.
	testutil.RunGit(t, remoteDir, "checkout", "-b", "feature")
	commitChartVersion(t, remoteDir, "apps", "demo", "v1.0.1", "r1", "1.0.1")
	testutil.RunGit(t, remoteDir, "add", "-A")
	testutil.RunGit(t, remoteDir, "commit", "-S", "-m", "feature release")
	testutil.RunGit(t, remoteDir, "checkout", "main")
	testutil.RunGit(t, remoteDir, "-c", "tag.gpgsign=false", "tag", "v1.0.0", rev1)

	globalCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  repos:\n    rewrite:\n      "+testChartsRepo+": "+remoteDir+"\n"), 0o600))

	cacheDir := t.TempDir()
	_, errOut, err := runOctoPlain(t, t.TempDir(), globalCfg, "verify", "--progress", "plain", "--repo", testChartsRepo, "--cache-dir", cacheDir)
	require.NoError(t, err)
	require.Contains(t, errOut, "refs 4 refs verified, 2 active key(s)")
	require.Contains(t, errOut, "tip ")
	require.Contains(t, errOut, "charts 1 valid")

	// An unsigned commit buried on the side branch fails the whole run, naming the SHA.
	testutil.RunGit(t, remoteDir, "checkout", "feature")
	require.NoError(t, os.WriteFile(filepath.Join(remoteDir, "stray.txt"), []byte("x\n"), 0o600))
	testutil.RunGit(t, remoteDir, "add", "-A")
	testutil.RunGit(t, remoteDir, "-c", "commit.gpgsign=false", "commit", "-m", "unsigned stray")
	revUnsigned := testutil.RunGit(t, remoteDir, "rev-parse", "HEAD")
	testutil.RunGit(t, remoteDir, "checkout", "main")

	_, err = runOctoCmd(t, t.TempDir(), globalCfg, "verify", "--repo", testChartsRepo, "--cache-dir", cacheDir)
	require.ErrorIs(t, err, octogit.ErrUnsignedCommit)
	require.ErrorContains(t, err, revUnsigned)
}

// TestOctoVerifyDirLocalVet covers `octo verify --dir`: module-wide CUE vet
// plus chart validation on the working tree, with no git/trust checks.
func TestOctoVerifyDirLocalVet(t *testing.T) {
	testutil.GitIdentity(t)

	runOcto := func(cwd string, args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, append([]string{"octo"}, args...))
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), err
	}

	// Clean module: repo root + one valid chart.
	base := t.TempDir()
	repoDir := filepath.Join(base, "charts")
	_, err := runOcto(base, "chart", "init", "--repo", repoDir)
	require.NoError(t, err)
	_, err = runOcto(repoDir, "chart", "init", filepath.Join(repoDir, "apps", "demo", "v1.0.0", "r1"))
	require.NoError(t, err)

	_, errOut, err := runOctoPlain(t, repoDir, "", "verify", "--progress", "plain", "--dir", repoDir)
	require.NoError(t, err)
	require.Contains(t, errOut, "module Clean")
	require.Contains(t, errOut, "charts 1 valid")

	// Broken cross-file reference under packages/ fails the vet, naming it.
	pkgKindDir := filepath.Join(repoDir, "packages", "library")
	require.NoError(t, os.MkdirAll(pkgKindDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(pkgKindDir, "broken.cue"), []byte("package library\n\nx: missingField\n"), 0o600))
	_, _, err = runOctoPlain(t, repoDir, "", "verify", "--progress", "plain", "--dir", repoDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "library")
}

func TestOctoPullRefusesTamperedDeploymentChain(t *testing.T) {
	remoteDir, _, _ := setupSignedChartsRemote(t)
	rev1 := testutil.RunGit(t, remoteDir, "rev-parse", "HEAD")
	deployDir, cacheDir, globalCfg := setupPullDeployment(t, remoteDir, rev1)

	// An attacker commits on top of the deployment chain with an unknown key.
	attackerPriv, _ := testutil.GenSSHKeyPair(t, t.TempDir(), "attacker")
	cfgPath := filepath.Join(t.TempDir(), "gitconfig")
	content := "[user]\n\tname = Attacker\n\temail = attacker@example.com\n\tsigningKey = " + attackerPriv + "\n[gpg]\n\tformat = ssh\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(content), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", cfgPath)
	testutil.RunGit(t, deployDir, "commit", "--allow-empty", "-m", "tamper")

	_, err := runOctoCmd(t, deployDir, globalCfg, "pull", "--cache-dir", cacheDir)
	require.Error(t, err)
	require.ErrorIs(t, err, octogit.ErrUnsignedCommit)
	require.Contains(t, err.Error(), "verifying deployment repository")
}
