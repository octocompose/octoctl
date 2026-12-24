package initx_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/octocompose/octoctl/internal/testutil"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/initx"
	"github.com/octocompose/octoctl/internal/octo"
)

func TestInitDeprecatedPromptAndPostPromptMessages(t *testing.T) {
	testutil.GitIdentity(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("INCUS_REMOTE", "")
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")

	chartDir := filepath.Join(t.TempDir(), "pdns")
	require.NoError(t, os.MkdirAll(filepath.Join(chartDir, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "cue.mod", "module.cue"),
		[]byte("module: \"example.com/pdns\"\nlanguage: version: \"v0.18.0\"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"), []byte(`package pdns
meta: name: "pdns"
values: {
	admin_port: *80 | int @init(prompt) @deprecated(use values.ports.admin."80")
	silent_old: *"legacy" | string @deprecated(never prompted)
	prefix: *"dns-" | string @init(prompt)
	admin: *true | bool @init(prompt)
}
"x-octocompose": {
	if values.admin {
		warnings: ["Disable \"Allow user sign up\" right after creating your user."]
	}
	info: ["Point your clients' DNS at \(values.prefix)dnscrypt-proxy."]
}
services: web: {
	image: "docker.io/example/pdns:1"
	"x-octocompose": deprecated: "bind tag v13"
}
`), 0o600))

	workDir := t.TempDir()
	destDir := filepath.Join(workDir, "deploy")
	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(workDir, nil)
	eng.GlobalConfigPath = ""
	// Answers: project name, admin_port, prefix, admin.
	eng.In = strings.NewReader("pdns-stack\n8080\nmy-\ntrue\n")
	eng.Out = &out
	eng.Err = &errBuf

	err := initx.UserDeployment(context.Background(), eng, initx.DeployOptions{
		ChartArg:   chartDir,
		DestDir:    destDir,
		ExplicitOp: "podman",
		Format:     "yaml",
		CacheDir:   t.TempDir(),
		Yes:        true,
	})
	require.NoError(t, err)

	transcript := out.String()
	require.Contains(t, transcript, "deprecated: use values.ports.admin.\"80\", still accepted\n")
	require.NotContains(t, transcript, "never prompted")

	warnLine := "warning: Disable \"Allow user sign up\" right after creating your user.\n"
	depLine := "deprecated: bind tag v13\n"
	infoLine := "info: Point your clients' DNS at my-dnscrypt-proxy.\n"
	initLine := "initialized deployment in "

	warnIdx := strings.Index(transcript, warnLine)
	depIdx := strings.Index(transcript, depLine)
	infoIdx := strings.Index(transcript, infoLine)
	initIdx := strings.Index(transcript, initLine)
	require.Greater(t, warnIdx, -1)
	require.Greater(t, depIdx, warnIdx)
	require.Greater(t, infoIdx, depIdx)
	require.Greater(t, initIdx, infoIdx)
}
