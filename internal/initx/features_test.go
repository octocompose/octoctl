package initx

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

// chartsRepoDir returns the sibling ../charts repo if present, else skips.
func chartsRepoDir(t *testing.T) string {
	t.Helper()
	repo, err := filepath.Abs("../../../charts")
	require.NoError(t, err)
	_, statErr := os.Stat(filepath.Join(repo, "cue.mod", "module.cue"))
	if statErr != nil {
		t.Skip("sibling ../charts repository not present")
	}
	return repo
}

func runPdnsInit(t *testing.T, globalConfig string, answers string) (string, string) {
	t.Helper()
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	pdnsDir := filepath.Join(chartsRepoDir(t), "apps", "pdns", "v5.1.5", "r1")
	destDir := filepath.Join(t.TempDir(), "deploy")

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(globalConfig), 0o600))

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(destDir, []string{"octo", "init", pdnsDir, destDir})
	eng.GlobalConfigPath = cfgPath
	eng.In = strings.NewReader(answers)
	eng.Out = &out
	eng.Err = &errBuf

	err := UserDeployment(context.Background(), eng, DeployOptions{
		ChartArg:   pdnsDir,
		DestDir:    destDir,
		TargetName: "default",
		ExplicitOp: "incus",
		Format:     "yaml",
		Yes:        true,
	})
	require.NoError(t, err, errBuf.String())

	compose, err := os.ReadFile(filepath.Join(destDir, "compose.yaml"))
	require.NoError(t, err)
	return out.String(), string(compose)
}

func TestInitPromptsFeatureValues(t *testing.T) {
	out, compose := runPdnsInit(t, `
octoctl:
  features:
    incus-network:
      incus:
        local: {}
`, strings.Join([]string{
		"",             // project name
		"",             // prefix -> pdns-
		"",             // admin -> true
		"example.test", // zone
		"10.88.4.1/24", // feature: subnet
		"10.88.4.1",    // feature: gateway
		"",             // feature: nat -> true
		"pdns-mariadb", // feature: service selection
		"10.88.4.11",   // feature: pdns-mariadb ipv4
		"N",            // skip age identity generation
	}, "\n")+"\n")

	// The global block is prompted once.
	require.Equal(t, 1, strings.Count(out, "values.global.network.subnet"))
	require.Contains(t, out, "Feature incus-network:")

	// Per-service values loop only over the chart's candidates.
	require.Contains(t, out, "- pdns-mariadb")
	require.Contains(t, out, "- pdns-dnscrypt-proxy")
	require.NotContains(t, out, "- pdns-admin")

	// The answers land under the feature's values; unanswered fields stay
	// commented rather than written as defaults.
	require.Contains(t, compose, "octoctl:\n    features:\n      incus-network:\n        incus:\n          \"local\":")
	require.Contains(t, compose, "subnet: 10.88.4.1/24")
	require.Contains(t, compose, "gateway: 10.88.4.1")
	require.Contains(t, compose, "nat: true")
	require.Contains(t, compose, "# name: default")
	require.Contains(t, compose, "services:\n              pdns-mariadb:\n                  ipv4: 10.88.4.11")
}

func TestInitInactiveFeatureWritesNothing(t *testing.T) {
	_, compose := runPdnsInit(t, `
octoctl:
  features:
    incus-network:
      docker:
        local: {}
`, strings.Join([]string{
		"",             // project name
		"",             // prefix -> pdns-
		"",             // admin -> true
		"example.test", // zone
		"N",            // skip age identity generation
	}, "\n")+"\n")

	require.NotContains(t, compose, "features:")
	require.NotContains(t, compose, "incus-network")
}
