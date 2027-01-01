package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
)

func TestCompletion(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("OCTOCOMPOSE_PROJECT_DIRECTORY", "")

	cwd := t.TempDir()
	for _, dir := range []string{"prod@incus", "staging@docker", "malformed"} {
		require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "targets", dir), 0o750))
	}

	sub := filepath.Join(cwd, "sub")
	for _, dir := range []string{"dev@incus", "other@podman"} {
		require.NoError(t, os.MkdirAll(filepath.Join(sub, "octocompose", "targets", dir), 0o750))
	}

	binDir := t.TempDir()
	engineLog := filepath.Join(t.TempDir(), "engine.log")
	for _, name := range []string{"incus-compose", "podman", "docker"} {
		writeFakeBin(t, binDir, name, `printf '%s\n' "$*" >> "`+engineLog+`"`)
	}
	t.Setenv("PATH", binDir)

	runCmd := func(args ...string) string {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, args)
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		require.NoError(t, err)
		require.NoFileExists(t, engineLog)
		return out.String()
	}

	// octo completes the management commands (stable subset; self-update is
	// conditional and help is urfave's addition).
	out := runCmd("octo", "--generate-shell-completion")
	for _, name := range []string{"config", "trust", "targets", "init", "pull", "verify", "upgrade", "secrets", "chart"} {
		require.Contains(t, out, name+":")
	}

	// octo config completes its children.
	out = runCmd("octo", "config", "--generate-shell-completion")
	for _, name := range []string{"validate:", "show:", "diff:"} {
		require.Contains(t, out, name)
	}
	require.NotContains(t, out, "init:")

	// Leading -t/-o complete values without touching the engine.
	targets := "prod@incus\nstaging@docker\n"
	require.Equal(t, targets, runCmd("-t", "--generate-shell-completion"))
	require.Equal(t, targets, runCmd("--target", "--generate-shell-completion"))

	// -P redirects the layout the targets are read from.
	require.Equal(t, "dev@incus\nother@podman\n",
		runCmd("-P", "sub", "-t", "--generate-shell-completion"))

	operators := "incus\npodman\ndocker\n"
	require.Equal(t, operators, runCmd("-o", "--generate-shell-completion"))
	require.Equal(t, operators, runCmd("--operator", "--generate-shell-completion"))

	// -P completes the directories of the working directory; deeper paths are
	// completed natively by the shells, ~ and variables included.
	require.Equal(t, "octocompose/\nsub/\n", runCmd("-P", "--generate-shell-completion"))
	require.Equal(t, "octocompose/\nsub/\n", runCmd("--project-directory", "--generate-shell-completion"))

	// An invalid -P keeps a TAB silent; a real run reports the same error.
	require.Empty(t, runCmd("-P", "does-not-exist", "-t", "--generate-shell-completion"))

	// The global flags peeled after "octo" complete there too: -P values are
	// directories of the (possibly redirected) working directory, target
	// values still answer, and a bad -P after octo stays silent.
	require.Equal(t, "octocompose/\nsub/\n", runCmd("octo", "-P", "--generate-shell-completion"))
	require.Equal(t, "octocompose/\nsub/\n", runCmd("octo", "--project-directory", "--generate-shell-completion"))
	require.Equal(t, targets, runCmd("octo", "-t", "--generate-shell-completion"))
	require.Equal(t, "dev@incus\nother@podman\n",
		runCmd("octo", "-P", "sub", "-t", "--generate-shell-completion"))
	require.Empty(t, runCmd("octo", "-P", "does-not-exist", "-t", "--generate-shell-completion"))

	// The post-octo global flag names are offered on the octo command, and
	// "version" as a positional there; after a command group they are not.
	// Short flag names are not completed, matching urfave's own flags.
	out = runCmd("octo", "--p", "--generate-shell-completion")
	require.Contains(t, out, "--project-directory")
	out = runCmd("octo", "--v", "--generate-shell-completion")
	require.Contains(t, out, "--version")
	out = runCmd("octo", "vers", "--generate-shell-completion")
	require.Contains(t, out, "version")
	require.Contains(t, out, "verify")
	out = runCmd("octo", "config", "--p", "--generate-shell-completion")
	require.NotContains(t, out, "--project-directory")

	// A command completes the values of the flags it accepts.
	require.Equal(t, targets, runCmd("octo", "config", "-t", "--generate-shell-completion"))
	require.Equal(t, operators, runCmd("octo", "config", "-o", "--generate-shell-completion"))
	require.Equal(t, operators, runCmd("octo", "init", "-o", "--generate-shell-completion"))

	// --target/--operator are global to the octo namespace, so a command that
	// only inherits them offers the same values.
	require.Equal(t, targets, runCmd("octo", "pull", "-t", "--generate-shell-completion"))

	// With the value present, octo completes commands again, not targets.
	out = runCmd("octo", "-t", "prod", "--generate-shell-completion")
	require.Contains(t, out, "config:")
	require.NotContains(t, out, "prod@incus")

	// completion emits the shell scripts, each with rules that complete path
	// arguments natively: the request the scripts send drops the word being
	// completed, so the CLI could not expand ~ or variables in it. This covers
	// --project-directory and the positional path arguments of the octo
	// management commands.
	script := runCmd("completion", "bash")
	require.Contains(t, script, "-F __octoctl_bash_autocomplete octoctl")
	require.Contains(t, script, "__octoctl_bash_autocomplete_cli")
	require.Contains(t, script, "_filedir -d")
	require.Contains(t, script, "__octoctl_complete_dir")
	require.Contains(t, script, `"chart push"|"chart init"|"chart package"|"chart copy"`)
	require.Contains(t, script, `"secrets rekey"`)

	zshScript := runCmd("completion", "zsh")
	require.Contains(t, zshScript, "#compdef octoctl")
	require.Contains(t, zshScript, "_octoctl_cli")
	require.Contains(t, zshScript, "_files -/")
	require.Contains(t, zshScript, `"chart push"|"chart init"|"chart package"|"chart copy"`)
	require.Contains(t, zshScript, `"secrets rekey"`)

	fishScript := runCmd("completion", "fish")
	require.Contains(t, fishScript,
		"complete -c octoctl -s P -x -a '(__fish_complete_directories)'")
	require.Contains(t, fishScript,
		"complete -c octoctl -l project-directory -x -a '(__fish_complete_directories)'")
	require.Contains(t, fishScript, "__octoctl_path_arg")
	require.Contains(t, fishScript,
		"complete -c octoctl -n '__octoctl_path_arg' -x -a '(__fish_complete_directories)'")

	// Round trip: the marker the emitted script appends must be the one the
	// CLI answers, so an urfave bump renaming it is caught here.
	marker := ""
	for _, field := range strings.Fields(script) {
		if strings.HasPrefix(field, "--") {
			marker = strings.TrimSuffix(field, "'")
			break
		}
	}
	require.Equal(t, shellCompletionFlag, marker)
}

func TestCompletionPassesThrough(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("CONTAINER_CONNECTION", "")
	t.Setenv("CONTAINER_HOST", "")

	binDir := t.TempDir()
	engineLog := filepath.Join(t.TempDir(), "engine.log")
	cobra := `for a in "$@"; do printf '[%s]' "$a"; done > "` + engineLog + `"
printf 'up\tCreate: and start\nweb:80\n:4\n'`
	writeFakeBin(t, binDir, "docker", cobra)
	writeFakeBin(t, binDir, "podman", cobra)
	writeFakeBin(t, binDir, "incus-compose", `for a in "$@"; do printf '[%s]' "$a"; done > "`+engineLog+`"
echo 'healthd:Manage the sidecar'`)
	t.Setenv("PATH", binDir)

	cwd := t.TempDir()
	complete := func(args ...string) (string, string) {
		t.Helper()
		out, err := runCmdAt(t, cwd, "", append(args, "--generate-shell-completion")...)
		require.NoError(t, err)
		argv, err := os.ReadFile(engineLog)
		require.NoError(t, err)

		return out, string(argv)
	}

	const octoLine = "octo:OctoCompose management commands\n"
	out, argv := complete("-o", "incus")
	require.Equal(t, "healthd:Manage the sidecar\n"+octoLine, out)
	require.Equal(t, "[--generate-shell-completion]", argv)

	out, argv = complete("-o", "docker")
	require.Equal(t, "up:Create: and start\nweb\\:80\n"+octoLine, out)
	require.Equal(t, "[__complete][compose][]", argv)

	out, argv = complete("-o", "podman", "up", "--de")
	require.Equal(t, "up:Create: and start\nweb\\:80\n", out)
	require.Equal(t, "[compose][__complete][up][--de]", argv)

	// Service names come from the last build; completion itself never renders.
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte("name: demo\n"), 0o600))
	_, argv = complete("-o", "docker", "logs")
	require.Equal(t, "[__complete][compose][logs][]", argv)
	require.NoDirExists(t, filepath.Join(cwd, "builds"))

	build := filepath.Join(cwd, "builds", "default@docker", "demo", "compose.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(build), 0o750))
	require.NoError(t, os.WriteFile(build, nil, 0o600))
	_, argv = complete("-o", "docker", "logs")
	require.Equal(t, "[__complete][compose][-f]["+build+"][logs][]", argv)

	// Without a working engine octo is still offered.
	writeFakeBin(t, binDir, "docker", "exit 1")
	out, _ = complete("-o", "docker")
	require.Equal(t, octoLine, out)
}
