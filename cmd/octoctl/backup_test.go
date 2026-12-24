package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/octocompose/octoctl/internal/testutil"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/octo"
)

func TestOctoBackupSubcommandsForwardArgvAndRemote(t *testing.T) {
	deployDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: demo-stack
services:
  web:
    image: docker.io/library/nginx:1.27
`), 0o600))
	targetDir := filepath.Join(deployDir, "octocompose", "targets", "prod@incus")
	require.NoError(t, os.MkdirAll(targetDir, 0o750))
	require.NoError(t, octo.WriteVar(targetDir, "remote", "prod-remote"))

	binDir := t.TempDir()
	callLog := filepath.Join(deployDir, "backup.log")
	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
echo "REMOTE=${INCUS_REMOTE} ARGS=$*" >> "`+callLog+`"
`)
	path, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+path)
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	cases := []struct {
		name     string
		args     []string
		wantTail string
	}{
		{
			name:     "create with engine flags and trailing target",
			args:     []string{"octo", "backup", "create", "-t", "prod@incus", "--name", "pre-maint", "--live", "--pool", "fast"},
			wantTail: "--os-env backup create --name pre-maint --live --pool fast",
		},
		{
			name:     "list with format",
			args:     []string{"octo", "backup", "-t", "prod@incus", "list", "--format", "json"},
			wantTail: "--os-env backup list --format json",
		},
		{
			name:     "verify with timestamp and leading target",
			args:     []string{"-t", "prod@incus", "octo", "backup", "verify", "2026-12-14T12:00:00Z"},
			wantTail: "--os-env backup verify 2026-12-14T12:00:00Z",
		},
		{
			name:     "restore with name, volume, and yes",
			args:     []string{"octo", "backup", "restore", "-t", "prod@incus", "--name", "pre-maint", "--volume", "data", "--yes"},
			wantTail: "--os-env backup restore --name pre-maint --volume data --yes",
		},
		{
			name:     "delete with keep-last",
			args:     []string{"octo", "backup", "-t", "prod@incus", "delete", "--keep-last", "3"},
			wantTail: "--os-env backup delete --keep-last 3",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(callLog)
			var out, errBuf bytes.Buffer
			eng := octo.NewEngine(deployDir, tc.args)
			eng.GlobalConfigPath = ""
			eng.Out = &out
			eng.Err = &errBuf

			require.NoError(t, run(context.Background(), eng))
			require.Empty(t, errBuf.String())

			logged, err := os.ReadFile(callLog)
			require.NoError(t, err)
			line := strings.TrimSpace(string(logged))
			require.Contains(t, line, "REMOTE=prod-remote ")
			require.Contains(t, line, filepath.Join(deployDir, "builds", "prod@incus", "demo-stack", "compose.yaml"))
			require.True(t, strings.HasSuffix(line, tc.wantTail), "got: %s", line)
		})
	}
}

func TestOctoBackupFailsWithErrNoBackupExtensionOnNonIncus(t *testing.T) {
	for _, opName := range []string{"docker", "podman"} {
		t.Run(opName, func(t *testing.T) {
			deployDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: demo-stack
services:
  web:
    image: docker.io/library/nginx:1.27
`), 0o600))

			var out, errBuf bytes.Buffer
			eng := octo.NewEngine(deployDir, []string{"octo", "backup", "create", "-o", opName})
			eng.GlobalConfigPath = ""
			eng.Out = &out
			eng.Err = &errBuf

			err := run(context.Background(), eng)
			require.ErrorIs(t, err, octo.ErrNoBackupExtension)
			require.Contains(t, err.Error(), opName)
		})
	}
}

func TestOctoBackupOnOptedOutDeploymentWarnsAndRuns(t *testing.T) {
	deployDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte(`
name: demo-stack
x-octocompose:
  octoctl:
    backup: off
services:
  web:
    image: docker.io/library/nginx:1.27
`), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(deployDir, "octocompose", "targets", "default@incus"), 0o750))

	binDir := t.TempDir()
	callLog := filepath.Join(deployDir, "backup.log")
	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
echo "$*" >> "`+callLog+`"
`)
	path, _ := os.LookupEnv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+path)
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(deployDir, []string{"octo", "backup", "create", "--name", "manual"})
	eng.GlobalConfigPath = ""
	eng.Out = &out
	eng.Err = &errBuf

	require.NoError(t, run(context.Background(), eng))
	require.Contains(t, errBuf.String(), "deployment has backups disabled (x-octocompose.octoctl.backup: off)")

	logged, err := os.ReadFile(callLog)
	require.NoError(t, err)
	require.Contains(t, string(logged), "backup create --name manual")
}

func TestOctoUpgradeBackupSkipAndRestore(t *testing.T) {
	t.Run("--no-backup skips create and restores pins only on failure", func(t *testing.T) {
		deployDir, cacheDir, callLog := setupDemoUpgrade(t)
		_, err := runOcto(t, deployDir, "up")
		require.NoError(t, err)

		t.Setenv("FAIL_ON", "nginx:1.27.10")
		out, err := runUpgrade(t, deployDir, cacheDir, "--no-backup")
		require.Error(t, err)
		require.Contains(t, out, "no pre-upgrade data backup was taken; restoring pins only")

		calls := engineCalls(t, callLog)
		for _, c := range calls {
			require.NotContains(t, c, "backup create")
			require.NotContains(t, c, "backup restore")
		}
	})

	t.Run("backup: off in deployment skips create", func(t *testing.T) {
		deployDir, cacheDir, callLog := setupDemoUpgrade(t)
		composePath := filepath.Join(deployDir, "compose.yaml")
		raw, err := os.ReadFile(composePath)
		require.NoError(t, err)
		updated := strings.Replace(string(raw), "  octoctl:\n", "  octoctl:\n    backup: off\n", 1)
		require.NoError(t, os.WriteFile(composePath, []byte(updated), 0o600))

		_, err = runUpgrade(t, deployDir, cacheDir)
		require.NoError(t, err)

		calls := engineCalls(t, callLog)
		for _, c := range calls {
			require.NotContains(t, c, "backup create")
		}
	})

	t.Run("global backup: off skips create and deployment backup: auto overrides it", func(t *testing.T) {
		deployDir, cacheDir, callLog := setupDemoUpgrade(t)
		globalCfg := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(globalCfg, []byte("octoctl:\n  backup: off\n"), 0o600))

		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(deployDir, []string{"octo", "upgrade", "--cache-dir", cacheDir, "--to", "v1.1.0/r10"})
		eng.GlobalConfigPath = globalCfg
		eng.Out = &out
		eng.Err = &errBuf
		require.NoError(t, run(context.Background(), eng))

		calls := engineCalls(t, callLog)
		for _, c := range calls {
			require.NotContains(t, c, "backup create")
		}

		// Deployment backup: auto overrides global backup: off.
		composePath := filepath.Join(deployDir, "compose.yaml")
		raw, err := os.ReadFile(composePath)
		require.NoError(t, err)
		updated := strings.Replace(string(raw), "  octoctl:\n", "  octoctl:\n    backup: auto\n", 1)
		require.NoError(t, os.WriteFile(composePath, []byte(updated), 0o600))
		_ = os.Remove(callLog)

		out.Reset()
		errBuf.Reset()
		eng = octo.NewEngine(deployDir, []string{"octo", "upgrade", "--cache-dir", cacheDir})
		eng.GlobalConfigPath = globalCfg
		eng.Out = &out
		eng.Err = &errBuf
		require.NoError(t, run(context.Background(), eng))

		calls = engineCalls(t, callLog)
		require.Contains(t, calls[0], "backup create --name default@incus-")
	})

	t.Run("failed upgrade restores the exact backup name it created", func(t *testing.T) {
		deployDir, cacheDir, callLog := setupDemoUpgrade(t)
		_, err := runOcto(t, deployDir, "up")
		require.NoError(t, err)

		t.Setenv("FAIL_ON", "nginx:1.27.10")
		_, err = runUpgrade(t, deployDir, cacheDir)
		require.Error(t, err)

		calls := engineCalls(t, callLog)
		nameRe := regexp.MustCompile(`backup (create|restore) --name (default@incus-\d{8}T\d{6}Z)`)
		var createdName, restoredName string
		var restoreCount int
		for _, c := range calls {
			m := nameRe.FindStringSubmatch(c)
			if len(m) == 3 {
				if m[1] == "create" {
					createdName = m[2]
				}
				if m[1] == "restore" {
					restoredName = m[2]
					restoreCount++
					require.Contains(t, c, "--yes")
				}
			}
		}
		require.NotEmpty(t, createdName)
		require.Equal(t, 1, restoreCount)
		require.Equal(t, createdName, restoredName)
	})

	t.Run("restore failure reports both errors and stops without redeploying", func(t *testing.T) {
		deployDir, cacheDir, callLog := setupDemoUpgrade(t)
		_, err := runOcto(t, deployDir, "up")
		require.NoError(t, err)

		// Replace fake incus-compose to fail on both upgraded image and backup restore.
		binDir := t.TempDir()
		writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
echo "$*" >> "`+callLog+`"
case " $* " in
  *" backup restore "*) echo "simulated restore failure" >&2; exit 1 ;;
  *" up -d --remove-orphans "*) echo "simulated deploy failure" >&2; exit 1 ;;
esac
`)
		path, _ := os.LookupEnv("PATH")
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+path)

		_, err = runUpgrade(t, deployDir, cacheDir)
		require.Error(t, err)
		require.Contains(t, err.Error(), "upgrade step v1.1.0/r10 failed")
		require.Contains(t, err.Error(), "restoring pre-upgrade backup")

		calls := engineCalls(t, callLog)
		// Last call must be the failed backup restore (no redeploy after it).
		require.Contains(t, calls[len(calls)-1], "backup restore --name default@incus-")
	})

	t.Run("upgrade on docker warns and proceeds without backup", func(t *testing.T) {
		deployDir, cacheDir, _ := setupDemoUpgrade(t)
		// Move target dir from incus to docker.
		require.NoError(t, os.Rename(
			filepath.Join(deployDir, "octocompose", "targets", "default@incus"),
			filepath.Join(deployDir, "octocompose", "targets", "default@docker"),
		))
		binDir := t.TempDir()
		dockerLog := filepath.Join(deployDir, "docker.log")
		writeFakeBin(t, binDir, "docker", `
if [ "$1" = "compose" ] && [ "$2" = "ls" ]; then echo '[]'; exit 0; fi
echo "$*" >> "`+dockerLog+`"
`)
		path, _ := os.LookupEnv("PATH")
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+path)

		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(deployDir, []string{"octo", "upgrade", "--cache-dir", cacheDir})
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf

		require.NoError(t, run(context.Background(), eng))
		require.Contains(t, errBuf.String(), "no backup extension on docker; continuing without a data backup")
		logged, err := os.ReadFile(dockerLog)
		require.NoError(t, err)
		require.Contains(t, string(logged), "up -d --remove-orphans")
		require.NotContains(t, string(logged), "backup")
	})
}

func TestOctoInitBackupPromptByOperator(t *testing.T) {
	testutil.GitIdentity(t)
	chartDir := filepath.Join(t.TempDir(), "apps", "demo", "v1.0.0", "r1")
	require.NoError(t, os.MkdirAll(chartDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"), []byte(`package demo
meta: {
	name: "demo"
	appVersion: "1.0.0"
}
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "services.cue"), []byte(`package demo
services: web: image: "docker.io/library/nginx:1.27"
`), 0o600))

	t.Run("incus prompts and writes backup setting", func(t *testing.T) {
		deployDir := filepath.Join(t.TempDir(), "incus-app")
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(t.TempDir(), []string{"octo", "init", "-o", "incus", chartDir, deployDir})
		eng.GlobalConfigPath = ""
		eng.In = strings.NewReader("yaml\nincus-app\nlocal\noff\n")
		eng.Out = &out
		eng.Err = &errBuf

		require.NoError(t, run(context.Background(), eng))
		require.Contains(t, out.String(), "Automatic backups before upgrades (auto/off)")

		cfg, err := config.LoadDeploymentOctoctl(deployDir, "incus")
		require.NoError(t, err)
		require.Equal(t, "off", cfg.Backup)
	})

	t.Run("incus CUE writes backup setting", func(t *testing.T) {
		deployDir := filepath.Join(t.TempDir(), "incus-cue")
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(t.TempDir(), []string{"octo", "init", "-o", "incus", chartDir, deployDir})
		eng.GlobalConfigPath = ""
		eng.In = strings.NewReader("cue\nincus-cue\nlocal\n\n")
		eng.Out = &out
		eng.Err = &errBuf

		require.NoError(t, run(context.Background(), eng))
		require.Contains(t, out.String(), "Automatic backups before upgrades (auto/off)")

		cfg, err := config.LoadDeploymentOctoctl(deployDir, "incus")
		require.NoError(t, err)
		require.Equal(t, "auto", cfg.Backup)
	})

	t.Run("docker does not prompt and omits backup", func(t *testing.T) {
		deployDir := filepath.Join(t.TempDir(), "docker-app")
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(t.TempDir(), []string{"octo", "init", "-o", "docker", chartDir, deployDir})
		eng.GlobalConfigPath = ""
		// Format, project name, docker context (no backup prompt!).
		eng.In = strings.NewReader("yaml\ndocker-app\ndefault\n")
		eng.Out = &out
		eng.Err = &errBuf

		require.NoError(t, run(context.Background(), eng))
		require.NotContains(t, out.String(), "Automatic backups")

		raw, err := os.ReadFile(filepath.Join(deployDir, "compose.yaml"))
		require.NoError(t, err)
		require.NotContains(t, string(raw), "backup:")
	})
}
