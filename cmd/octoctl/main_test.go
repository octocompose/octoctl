package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/trust"
)

func writeFakeBin(t *testing.T, dir string, name string, script string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700))
}

func encryptSecret(t *testing.T, plaintext []byte, recipient age.Recipient) []byte {
	t.Helper()

	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, recipient)
	require.NoError(t, err)
	_, err = w.Write(plaintext)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	return buf.Bytes()
}

func TestPeelGlobalFlags(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")

	flags, rest, err := peelGlobalFlags([]string{"--target", "prod@incus", "--foo=bar", "up", "-d"})
	require.NoError(t, err)
	require.Equal(t, "prod@incus", flags.target)
	require.True(t, flags.targetExplicit)
	require.Equal(t, []string{"--foo=bar", "up", "-d"}, rest)

	flags, rest, err = peelGlobalFlags([]string{"-t=staging", "-o", "podman", "run", "--rm", "--", "bash"})
	require.NoError(t, err)
	require.Equal(t, "staging", flags.target)
	require.Equal(t, "podman", flags.operator)
	require.True(t, flags.operatorExplicit)
	require.Equal(t, []string{"run", "--rm", "--", "bash"}, rest)

	// Missing value returns error.
	_, _, err = peelGlobalFlags([]string{"--target"})
	require.Error(t, err)
	_, _, err = peelGlobalFlags([]string{"-o"})
	require.Error(t, err)

	// Env fallback applies when leading CLI flags are omitted.
	t.Setenv("OCTOCOMPOSE_TARGET", "env-target@docker")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "docker")
	flags, rest, err = peelGlobalFlags([]string{"ps"})
	require.NoError(t, err)
	require.Equal(t, "env-target@docker", flags.target)
	require.False(t, flags.targetExplicit)
	require.Equal(t, "docker", flags.operator)
	require.Equal(t, []string{"ps"}, rest)
}

func TestPassThroughAndHelpVersionFallback(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")
	t.Setenv("INCUS_REMOTE", "")

	cwd := t.TempDir()
	binDir := t.TempDir()
	argLog := filepath.Join(cwd, "args.log")

	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte(`
name: demo
services:
  web:
    image: nginx:1.27
`), 0o600))

	writeFakeBin(t, binDir, "incus-compose", `
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then exit 0; fi
if [ "$1" = "ls" ] && [ "$2" = "--all" ]; then echo '[]'; exit 0; fi
printf '%s\n' "$*" >> "`+argLog+`"
echo "engine-out:$*"
`)
	t.Setenv("PATH", binDir)

	runCmd := func(args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, args)
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), err
	}

	// Leading flags peeled, unknown engine flag and -- forwarded verbatim.
	out, err := runCmd("--target", "prod@incus", "--foo=bar", "up", "-d")
	require.NoError(t, err)
	wantCompose := filepath.Join(cwd, "builds", "prod@incus", "demo", "compose.yaml")
	require.Contains(t, out, "engine-out:-f "+wantCompose+" --os-env --progress=json --foo=bar up -d")

	// Top-level Compose commands (push, config, run --, ps, down) go straight to operator.
	out, err = runCmd("--target", "prod@incus", "run", "--rm", "--", "bash", "--help")
	require.NoError(t, err)
	require.Contains(t, out, "engine-out:-f "+wantCompose+" --os-env run --rm -- bash --help")

	out, err = runCmd("--target", "prod@incus", "ps")
	require.NoError(t, err)
	require.Contains(t, out, "engine-out:-f "+wantCompose+" --os-env ps")

	// --help and --version print octoctl header then forward to engine.
	out, err = runCmd("--help")
	require.NoError(t, err)
	require.Contains(t, out, "octoctl ")
	require.Contains(t, out, "engine-out:--help")

	out, err = runCmd("--version")
	require.NoError(t, err)
	require.Contains(t, out, "octoctl ")
	require.Contains(t, out, "engine-out:version")

	// When no operator is available, --help, --version, and bare octoctl still succeed with octoctl output.
	t.Setenv("PATH", t.TempDir())
	out, err = runCmd("--help")
	require.NoError(t, err)
	require.Contains(t, out, "OctoCompose commands:")

	out, err = runCmd()
	require.NoError(t, err)
	require.Contains(t, out, "OctoCompose commands:")

	out, err = runCmd("--version")
	require.NoError(t, err)
	require.Equal(t, "octoctl "+version+"\n", out)

	// --help with an unresolvable operator prints the octoctl header and returns the resolution error.
	out, err = runCmd("--operator", "bogus", "--help")
	require.ErrorIs(t, err, octo.ErrUnknownOperator)
	require.Contains(t, out, "OctoCompose commands:")

	// Non-help command with no operator returns ErrNoOperator.
	_, err = runCmd("up")
	require.ErrorIs(t, err, octo.ErrNoOperator)
}

func TestOctoConfigValidateShowDiff(t *testing.T) {
	t.Setenv("OCTOCOMPOSE_TARGET", "")
	t.Setenv("OCTOCOMPOSE_OPERATOR", "")

	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "compose.yaml"), []byte(`
name: myapp
x-octocompose:
  octoctl:
    registries:
      rewrite:
        docker.io: harbor.example.com/dockerhub
services:
  web:
    image: nginx:1.27
    secrets: [db_pass]
secrets:
  db_pass:
    file: ./octocompose/secrets/db_pass
`), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets"), 0o750))
	require.NoError(t, os.WriteFile(
		filepath.Join(cwd, "octocompose", "secrets", "db_pass.age"),
		encryptSecret(t, []byte("super-secret-do-not-leak"), id.Recipient()),
		0o600,
	))

	runCmd := func(args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, args)
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), err
	}

	// Validate supports --target before octo, after octo, and after subcommand.
	for _, argv := range [][]string{
		{"--target", "prod@incus", "octo", "config", "validate"},
		{"octo", "--target", "prod@incus", "config", "validate"},
		{"octo", "config", "validate", "--target", "prod@incus"},
	} {
		out, err := runCmd(argv...)
		require.NoError(t, err, "argv=%v", argv)
		require.Equal(t, "valid (prod@incus, project: myapp)\n", out)
	}

	// Validate --json emits structured JSON.
	out, err := runCmd("octo", "config", "validate", "--target", "prod@incus", "--json")
	require.NoError(t, err)
	var vRes struct {
		Valid   bool   `json:"valid"`
		Target  string `json:"target"`
		Project string `json:"project"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &vRes))
	require.True(t, vRes.Valid)
	require.Equal(t, "prod@incus", vRes.Target)
	require.Equal(t, "myapp", vRes.Project)

	// Conflicting --target or --operator between leading and octo flags errors.
	_, err = runCmd("--target", "a@incus", "octo", "config", "validate", "--target", "b@incus")
	require.ErrorIs(t, err, octo.ErrConflictingTarget)
	_, err = runCmd("--operator", "incus", "octo", "config", "validate", "--operator", "docker")
	require.ErrorIs(t, err, octo.ErrConflictingOperator)

	// Show renders rewritten image and NEVER leaks decrypted secrets or creates builds/.
	shown, err := runCmd("octo", "config", "show", "--target", "prod@incus")
	require.NoError(t, err)
	require.Contains(t, shown, "harbor.example.com/dockerhub/library/nginx:1.27")
	require.NotContains(t, shown, "super-secret-do-not-leak")
	require.NotContains(t, shown, "x-octocompose")
	require.NoDirExists(t, filepath.Join(cwd, "builds"))

	// Diff with no prior build shows full addition.
	diffInitial, err := runCmd("octo", "config", "diff", "--target", "prod@incus")
	require.NoError(t, err)
	require.Contains(t, diffInitial, "+name: myapp")
	require.NotContains(t, diffInitial, "super-secret-do-not-leak")

	// Write matching build -> diff is empty.
	buildFile := filepath.Join(cwd, "builds", "prod@incus", "myapp", "compose.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(buildFile), 0o750))
	require.NoError(t, os.WriteFile(buildFile, []byte(shown), 0o600))

	diffNone, err := runCmd("octo", "config", "diff", "--target", "prod@incus")
	require.NoError(t, err)
	require.Empty(t, diffNone)

	// Change compose.yaml image -> diff shows old line removed and new line added.
	updated := strings.ReplaceAll(shown, "nginx:1.27", "nginx:1.26")
	require.NoError(t, os.WriteFile(buildFile, []byte(updated), 0o600))

	diffChanged, err := runCmd("octo", "config", "diff", "--target", "prod@incus")
	require.NoError(t, err)
	require.Contains(t, diffChanged, "-    image: harbor.example.com/dockerhub/library/nginx:1.26")
	require.Contains(t, diffChanged, "+    image: harbor.example.com/dockerhub/library/nginx:1.27")
}

func TestOctoTrustCRUD(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/jochumdev/ssh_signing_keys":
			_ = json.NewEncoder(w).Encode([]trust.GitHubKey{
				{ID: 1, Title: "yubikey-1", Key: pubLine},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv("OCTOCOMPOSE_GITHUB_API", srv.URL)
	t.Setenv("GITHUB_TOKEN", "test-token")

	cwd := t.TempDir()
	runCmd := func(stdin string, args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		eng := octo.NewEngine(cwd, args)
		eng.GlobalConfigPath = ""
		eng.In = strings.NewReader(stdin)
		eng.Out = &out
		eng.Err = &errBuf
		err := run(context.Background(), eng)
		return out.String(), err
	}

	// Prompt declined aborts without writing keys.
	_, err = runCmd("n\n", "octo", "trust", "add", "github.com/octocompose/charts", "github:jochumdev")
	require.Error(t, err)

	// Prompt accepted pins key under octocompose/signers/github.com/octocompose/charts/.
	out, err := runCmd("y\n", "octo", "trust", "add", "github.com/octocompose/charts", "github:jochumdev")
	require.NoError(t, err)
	require.Contains(t, out, "pinned 1 key(s)")

	// List displays the pinned key fingerprint and active status.
	listed, err := runCmd("", "octo", "trust", "list", "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Contains(t, listed, "jochumdev/key-1.pub")
	require.Contains(t, listed, ssh.FingerprintSHA256(sshPub))
	require.Contains(t, listed, "\tactive")

	// When a revocation sidecar exists, list displays revoked until <RFC3339>.
	revokedUntil := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	require.NoError(t, trust.WriteRevocation(trust.SignersDir(cwd, "github.com/octocompose/charts"), "jochumdev/key-1.pub", revokedUntil, "rotated"))
	listedRevoked, err := runCmd("", "octo", "trust", "list", "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Contains(t, listedRevoked, "revoked until 2026-12-08T02:00:00Z")

	// Remove deletes both the signer and its .revoked sidecar so no orphan remains.
	_, err = runCmd("", "octo", "trust", "remove", "github.com/octocompose/charts", "jochumdev/key-1.pub")
	require.NoError(t, err)
	listedAfter, err := runCmd("", "octo", "trust", "list", "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Empty(t, listedAfter)
}

func TestSelfUpdateWritableAndRegistration(t *testing.T) {
	writableDir := t.TempDir()
	require.True(t, dirWritable(writableDir))

	roDir := filepath.Join(t.TempDir(), "ro")
	require.NoError(t, os.MkdirAll(roDir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(roDir, 0o700) })
	if os.Geteuid() != 0 {
		require.False(t, dirWritable(roDir))
	}

	// Non-semver dev builds must never panic and are treated as needing an update.
	require.False(t, isUpToDate("dev", "0.2.0"))
	require.False(t, isUpToDate("da1457f-dirty", "0.2.0"))
	require.False(t, isUpToDate("", "0.2.0"))
	require.False(t, isUpToDate("v0.1.0", "0.2.0"))
	require.True(t, isUpToDate("v0.2.0", "0.2.0"))
	require.True(t, isUpToDate("v0.3.0", "0.2.0"))

	// Running `octo --help` shows self-update when version != "latest" and test binary dir is writable.
	var out bytes.Buffer
	eng := octo.NewEngine(t.TempDir(), []string{"octo", "--help"})
	eng.GlobalConfigPath = ""
	eng.Out = &out
	eng.Err = &bytes.Buffer{}
	require.NoError(t, run(context.Background(), eng))
	require.Contains(t, out.String(), "self-update")
}

func TestOctoHelpPrintsFullCommandPrefix(t *testing.T) {
	cases := []struct {
		args     []string
		expected string
	}{
		{[]string{"octo", "--help"}, "octoctl octo [command [command options]]"},
		{[]string{"octo", "config", "--help"}, "octoctl octo config [command [command options]]"},
		{[]string{"octo", "config", "validate", "--help"}, "octoctl octo config validate [options]"},
	}

	for _, tc := range cases {
		var out bytes.Buffer
		eng := octo.NewEngine(t.TempDir(), tc.args)
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &bytes.Buffer{}
		err := run(context.Background(), eng)
		require.NoError(t, err)
		require.Contains(t, out.String(), tc.expected)
	}
}

func TestOctoUnknownSubcommandReturnsError(t *testing.T) {
	cases := []struct {
		args     []string
		expected string
	}{
		{[]string{"octo", "bogus"}, `unknown command "bogus" for "octoctl octo"`},
		{[]string{"octo", "push"}, `unknown command "push" for "octoctl octo"`},
		{[]string{"octo", "config", "bogus"}, `unknown command "bogus" for "octoctl octo config"`},
		{[]string{"octo", "trust", "bogus"}, `unknown command "bogus" for "octoctl octo trust"`},
		{[]string{"octo", "chart", "bogus"}, `unknown command "bogus" for "octoctl octo chart"`},
		{[]string{"octo", "chart", "sync-signers"}, `unknown command "sync-signers" for "octoctl octo chart"`},
		{[]string{"octo", "chart", "signers"}, `unknown command "signers" for "octoctl octo chart"`},
	}

	for _, tc := range cases {
		eng := octo.NewEngine(t.TempDir(), tc.args)
		eng.GlobalConfigPath = ""
		eng.Out = &bytes.Buffer{}
		eng.Err = &bytes.Buffer{}
		err := run(context.Background(), eng)
		require.Error(t, err)
		require.Contains(t, err.Error(), tc.expected)
	}
}

func TestProjectDirectoryFlag(t *testing.T) {
	parent := t.TempDir()
	projDir := filepath.Join(parent, "my-stack")
	require.NoError(t, os.MkdirAll(projDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(projDir, "compose.yaml"), []byte(`name: alt-dir-app
services:
  web:
    image: docker.io/library/nginx:1.27
`), 0o600))

	t.Run("-P relative path with octo config validate", func(t *testing.T) {
		var out bytes.Buffer
		eng := octo.NewEngine(parent, []string{"-P", "my-stack", "-o", "docker", "octo", "config", "validate"})
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &bytes.Buffer{}
		err := run(context.Background(), eng)
		require.NoError(t, err)
		require.Contains(t, out.String(), "project: alt-dir-app")
		require.Equal(t, projDir, eng.Cwd)
	})

	t.Run("--project-directory= and OCTOCOMPOSE_PROJECT_DIRECTORY", func(t *testing.T) {
		t.Setenv("OCTOCOMPOSE_PROJECT_DIRECTORY", projDir)
		var out bytes.Buffer
		eng := octo.NewEngine(t.TempDir(), []string{"-o", "docker", "octo", "config", "validate"})
		eng.GlobalConfigPath = ""
		eng.Out = &out
		eng.Err = &bytes.Buffer{}
		err := run(context.Background(), eng)
		require.NoError(t, err)
		require.Contains(t, out.String(), "project: alt-dir-app")
	})

	t.Run("missing directory errors", func(t *testing.T) {
		eng := octo.NewEngine(parent, []string{"--project-directory", "does-not-exist", "octo", "config", "validate"})
		eng.GlobalConfigPath = ""
		eng.Out = &bytes.Buffer{}
		eng.Err = &bytes.Buffer{}
		err := run(context.Background(), eng)
		require.Error(t, err)
		require.Contains(t, err.Error(), "project directory")
	})
}
