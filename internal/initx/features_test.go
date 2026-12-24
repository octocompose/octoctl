package initx

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/octocompose/octoctl/internal/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/octocompose/octoctl/internal/octo"
)

// testAppChart is a minimal but complete chart: one prompted value, one
// rendered service.
const testAppChart = `package testapp

meta: {
	name:        "testapp"
	appVersion:  "1.0.0"
	description: "synthetic chart for init feature tests"
	maintainers: ["test"]
}

values: {
	prefix: *"test-" | string @init(prompt)
}

services: {
	"\(values.prefix)web": {
		image: "docker.io/library/nginx:1.27"
	}
}
`

// testNetFeature is a synthetic feature: prompted global values (the CIDR
// pair), per-service static addresses, and the guard that rejects a static
// address without the pair.
const testNetFeature = `package feature

#Feature: {
	#Values: {
		subnet:  *"" | string @init(prompt)
		gateway: *"" | string @init(prompt)
		if subnet == "" || gateway == "" {
			services: [string]: ipv4: ""
		}
		services: [string]: {ipv4: *"" | string @init(prompt)}
	}
	#Project: {
		out: {
			if #Values.subnet != "" && #Values.gateway != "" {
				networks: default: ipam: config: [{subnet: #Values.subnet, gateway: #Values.gateway}]
			}
		}
	}
	#Service: {
		s: {ipv4: *"" | string}
		out: {
			if s.ipv4 != "" {
				networks: default: {ipv4_address: s.ipv4}
			}
		}
	}
}
`

// testPatternChart is a chart whose values carry a pattern-constrained
// field (static addresses keyed by rendered service name), like the ones
// charts get from lib/network.
const testPatternChart = `package patternapp

meta: {
	name:        "patternapp"
	appVersion:  "1.0.0"
	description: "synthetic chart for pattern values tests"
	maintainers: ["test"]
}

values: {
	// network is declared before prefix on purpose: like pdns's unification
	// order, it exercises the walker's deferral of per-service groups (the
	// rendered service names need the prefix answered first).
	network: {
		subnet:  *"" | string & =~#"^([0-9]{1,3}\.){3}[0-9]{1,3}/[0-9]{1,2}$"# @init(prompt)
		gateway: *"" | string & =~#"^([0-9]{1,3}\.){3}[0-9]{1,3}$"# @init(prompt)
		static: [string]: {ipv4: *"" | string & =~#"^([0-9]{1,3}\.){3}[0-9]{1,3}$"# @init(prompt)}
	}
	prefix: *"test-" | string @init(prompt)
}

services: {
	"\(values.prefix)web": {
		image: "docker.io/library/nginx:1.27"
	}
}
`

// testPortChart is a chart whose values carry published-port bindings,
// like the ones charts get from lib/ports (#Host is inlined because the
// synthetic repo cannot import the real library).
const testPortChart = `package portapp

meta: {
	name:        "portapp"
	appVersion:  "1.0.0"
	description: "synthetic chart for publish-ports tests"
	maintainers: ["test"]
}

#Host: {
	host: string & =~#"^(|((([0-9]{1,3}\.){3}[0-9]{1,3}):)?[0-9]{1,5})$"# @init(publish)
}

values: {
	prefix: *"test-" | string @init(prompt)
	ports: {
		web: {
			// A binding with a declared host side publishes by default.
			"8080/tcp": #Host & {host: *"8080" | string}
			// An empty default leaves the port unpublished.
			"9090": #Host & {host: *"" | string}
		}
	}
}

services: {
	"\(values.prefix)web": {
		image: "docker.io/library/nginx:1.27"
		ports: [for container, e in values.ports.web if e.host != "" {"\(e.host):\(container)"}]
	}
}
`

// featureTestRepo scaffolds a minimal chart repo: a module root shipping three
// charts (testapp, patternapp, portapp) and one feature (testnet).
func featureTestRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "cue.mod", "module.cue"), []byte("module: \"example.com/testrepo\"\nlanguage: {\n\tversion: \"v0.18.0\"\n}\n"), 0o600))
	featDir := filepath.Join(root, "features", "testnet", "r1")
	require.NoError(t, os.MkdirAll(featDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(featDir, "feature.cue"), []byte(testNetFeature), 0o600))
	for name, src := range map[string]string{
		"testapp":    testAppChart,
		"patternapp": testPatternChart,
		"portapp":    testPortChart,
	} {
		chartDir := filepath.Join(root, "apps", name, "r1")
		require.NoError(t, os.MkdirAll(chartDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(chartDir, "chart.cue"), []byte(src), 0o600))
	}
	return root
}

func runFeatureInit(t *testing.T, app string, format string, globalConfig string, answers string) (string, string) {
	t.Helper()
	testutil.GitIdentity(t)
	t.Setenv("INCUS_REMOTE", "")
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	chartDir := filepath.Join(featureTestRepo(t), "apps", app, "r1")
	destDir := filepath.Join(t.TempDir(), "deploy")

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(globalConfig), 0o600))

	var out, errBuf bytes.Buffer
	eng := octo.NewEngine(destDir, []string{"octo", "init", chartDir, destDir})
	eng.GlobalConfigPath = cfgPath
	eng.In = strings.NewReader(answers)
	eng.Out = &out
	eng.Err = &errBuf

	err := UserDeployment(context.Background(), eng, DeployOptions{
		ChartArg:   chartDir,
		DestDir:    destDir,
		TargetName: "default",
		ExplicitOp: "incus",
		Format:     format,
		Yes:        true,
	})
	require.NoError(t, err, errBuf.String())

	ext := ".yaml"
	if format == "cue" {
		ext = ".cue"
	}
	compose, err := os.ReadFile(filepath.Join(destDir, "compose"+ext))
	require.NoError(t, err)
	return out.String(), string(compose)
}

func TestInitPromptsFeatureValues(t *testing.T) {
	out, compose := runFeatureInit(t, "testapp", "yaml", `
octoctl:
  features:
    testnet:
      incus:
        local: {}
`, strings.Join([]string{
		"",             // project name -> testapp
		"",             // prefix -> test-
		"10.88.4.0/24", // feature: subnet
		"10.88.4.1",    // feature: gateway
		"test-web",     // feature: service selection
		"10.88.4.10",   // feature: test-web ipv4
		"N",            // skip age identity generation
	}, "\n")+"\n")

	// The global block is prompted once; the per-service loop proposes the
	// chart's rendered services.
	require.Equal(t, 1, strings.Count(out, "values.subnet"))
	require.Contains(t, out, "Feature testnet:")
	require.Contains(t, out, "- test-web")

	// The answers land under the feature's values; the per-service answers
	// must nest inside values (where the feature's #Values reads them),
	// not beside it.
	require.Contains(t, compose, "octoctl:\n    backup: auto\n    features:\n      testnet:\n        incus:\n          \"local\":")
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(compose), &doc))
	feats := doc["x-octocompose"].(map[string]any)["octoctl"].(map[string]any)["features"].(map[string]any)
	testnet := feats["testnet"].(map[string]any)["incus"].(map[string]any)["local"].(map[string]any)
	netValues := testnet["values"].(map[string]any)
	assert.Equal(t, "10.88.4.0/24", netValues["subnet"])
	assert.Equal(t, "10.88.4.1", netValues["gateway"])
	assert.Equal(t, map[string]any{"ipv4": "10.88.4.10"}, netValues["services"].(map[string]any)["test-web"])
}

func TestInitInactiveFeatureWritesNothing(t *testing.T) {
	_, compose := runFeatureInit(t, "testapp", "yaml", `
octoctl:
  features:
    testnet:
      docker:
        local: {}
`, strings.Join([]string{
		"",  // project name -> testapp
		"",  // prefix -> test-
		"N", // skip age identity generation
	}, "\n")+"\n")

	require.NotContains(t, compose, "features:")
	require.NotContains(t, compose, "testnet")
}

func TestInitPromptsPatternValuesPerService(t *testing.T) {
	out, compose := runFeatureInit(t, "patternapp", "yaml", `
octoctl:
  features: {}
`, strings.Join([]string{
		"",             // project name -> patternapp
		"",             // prefix -> test-
		"10.88.4.0/24", // network.subnet
		"10.88.4.1",    // network.gateway
		"test-web",     // pattern: service selection
		"10.88.4.10",   // pattern: test-web ipv4
		"N",            // skip age identity generation
	}, "\n")+"\n")

	// The pattern-constrained field proposes the chart's rendered services.
	require.Contains(t, out, "Per-service values apply to:")
	require.Contains(t, out, "- test-web")
	// The per-service group prompts after the prefix it renders names with.
	require.Less(t, strings.Index(out, "values.prefix"), strings.Index(out, "values.network.subnet"))

	// The per-service answer nests inside the chart values keyed by the
	// rendered service name.
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(compose), &doc))
	charts := doc["x-octocompose"].(map[string]any)["charts"].([]any)
	values := charts[0].(map[string]any)["values"].(map[string]any)
	network := values["network"].(map[string]any)
	assert.Equal(t, "10.88.4.0/24", network["subnet"])
	assert.Equal(t, "10.88.4.1", network["gateway"])
	static := network["static"].(map[string]any)
	assert.Equal(t, map[string]any{"ipv4": "10.88.4.10"}, static["test-web"])
}

func TestInitPatternSelectionNoneOmitsStatic(t *testing.T) {
	_, compose := runFeatureInit(t, "patternapp", "yaml", `
octoctl:
  features: {}
`, strings.Join([]string{
		"",             // project name -> patternapp
		"",             // prefix -> test-
		"10.88.4.0/24", // network.subnet
		"10.88.4.1",    // network.gateway
		"none",         // pattern: no service
		"N",            // skip age identity generation
	}, "\n")+"\n")

	// Selecting nothing leaves the pattern field out entirely; the plain
	// fields stay.
	require.NotContains(t, compose, "static")
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(compose), &doc))
	charts := doc["x-octocompose"].(map[string]any)["charts"].([]any)
	values := charts[0].(map[string]any)["values"].(map[string]any)
	network := values["network"].(map[string]any)
	assert.Equal(t, "10.88.4.0/24", network["subnet"])
	assert.Equal(t, "10.88.4.1", network["gateway"])
}

func TestInitPromptsPatternValuesCUEFormat(t *testing.T) {
	out, compose := runFeatureInit(t, "patternapp", "cue", `
octoctl:
  features: {}
`, strings.Join([]string{
		"",             // project name -> patternapp
		"",             // prefix -> test-
		"10.88.4.0/24", // network.subnet
		"10.88.4.1",    // network.gateway
		"test-web",     // pattern: service selection
		"10.88.4.10",   // pattern: test-web ipv4
		"N",            // skip age identity generation
	}, "\n")+"\n")

	require.Contains(t, out, "Per-service values apply to:")
	// Per-service blocks are braced structs with quoted keys.
	require.Contains(t, compose, "static: {")
	require.Contains(t, compose, `"test-web": {`)
	require.Contains(t, compose, `ipv4: "10.88.4.10"`)
}

func TestInitPromptsRejectsMismatchedShape(t *testing.T) {
	out, compose := runFeatureInit(t, "patternapp", "yaml", `
octoctl:
  features: {}
`, strings.Join([]string{
		"",             // project name -> patternapp
		"",             // prefix -> test-
		"24",           // network.subnet: rejected, not a CIDR
		"10.88.4.0/24", // network.subnet, retried
		"10.88.4.1",    // network.gateway
		"test-web",     // pattern: service selection
		"999",          // test-web ipv4: rejected, not an address
		"10.88.4.10",   // test-web ipv4, retried
		"N",            // skip age identity generation
	}, "\n")+"\n")

	// Both mismatches are refused at prompt time, with the shape in the
	// message.
	require.Equal(t, 2, strings.Count(out, "does not match"))
	require.Contains(t, out, `[0-9]{1,3}/[0-9]{1,2}`)

	var doc map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(compose), &doc))
	charts := doc["x-octocompose"].(map[string]any)["charts"].([]any)
	values := charts[0].(map[string]any)["values"].(map[string]any)
	network := values["network"].(map[string]any)
	assert.Equal(t, "10.88.4.0/24", network["subnet"])
	assert.Equal(t, map[string]any{"ipv4": "10.88.4.10"},
		network["static"].(map[string]any)["test-web"])
}

func TestInitQuotesNumericStringAnswers(t *testing.T) {
	_, compose := runFeatureInit(t, "testapp", "yaml", `
octoctl:
  features: {}
`, strings.Join([]string{
		"",   // project name -> testapp
		"24", // prefix: a string answer that reads as a YAML number
		"N",  // skip age identity generation
	}, "\n")+"\n")

	// "24" must reach the compose file quoted, or it changes type to an
	// int on the way back in and fails the chart's string schema.
	require.Contains(t, compose, `prefix: "24"`)
	require.NotContains(t, compose, "prefix: 24")
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(compose), &doc))
	charts := doc["x-octocompose"].(map[string]any)["charts"].([]any)
	values := charts[0].(map[string]any)["values"].(map[string]any)
	assert.Equal(t, "24", values["prefix"])
}

func TestFormatKeyQuotesNonIdentifiersForCUE(t *testing.T) {
	t.Parallel()

	// Identifiers stay plain; anything CUE cannot parse as one is quoted,
	// and YAML keeps every key plain.
	assert.Equal(t, "prefix", formatKey("prefix", "cue"))
	assert.Equal(t, "_app", formatKey("_app", "cue"))
	assert.Equal(t, `"53/tcp"`, formatKey("53/tcp", "cue"))
	assert.Equal(t, `"pdns-admin"`, formatKey("pdns-admin", "cue"))
	assert.Equal(t, "53/tcp", formatKey("53/tcp", "yaml"))
	// A key YAML would read as an int is quoted, or the values fill turns
	// it into a Go int key and breaks the chart's interpolated fields.
	assert.Equal(t, `"8081"`, formatKey("8081", "yaml"))
}

func TestInitPromptsPublishPorts(t *testing.T) {
	out, compose := runFeatureInit(t, "portapp", "yaml", `
octoctl:
  features: {}
`, strings.Join([]string{
		"",      // project name -> portapp
		"",      // prefix -> test-
		"18080", // 8080/tcp: publish on 18080
		"",      // 9090: keep the empty default (unpublished)
		"N",     // skip age identity generation
	}, "\n")+"\n")

	// The binding asks where to publish; a blank keeps the declared host
	// side, and the explicit "" leaves the port unpublished.
	require.Contains(t, out, `Which port do you want to publish 8080/tcp to ("" means none) [8080]`)
	require.Contains(t, out, `Which port do you want to publish 9090 to ("" means none):`)

	var doc map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(compose), &doc))
	charts := doc["x-octocompose"].(map[string]any)["charts"].([]any)
	values := charts[0].(map[string]any)["values"].(map[string]any)
	ports := values["ports"].(map[string]any)["web"].(map[string]any)
	assert.Equal(t, "18080", ports["8080/tcp"].(map[string]any)["host"])
	assert.Equal(t, "", ports["9090"].(map[string]any)["host"])
}

func TestInitPublishExplicitEmptyUnpublishes(t *testing.T) {
	_, compose := runFeatureInit(t, "portapp", "yaml", `
octoctl:
  features: {}
`, strings.Join([]string{
		"",     // project name -> portapp
		"",     // prefix -> test-
		"\"\"", // 8080/tcp: explicit empty -> unpublished
		"",     // 9090: keep the empty default
		"N",    // skip age identity generation
	}, "\n")+"\n")

	// The explicit "" clears the declared host side, which the render
	// reads as unpublished.
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(compose), &doc))
	charts := doc["x-octocompose"].(map[string]any)["charts"].([]any)
	values := charts[0].(map[string]any)["values"].(map[string]any)
	ports := values["ports"].(map[string]any)["web"].(map[string]any)
	assert.Equal(t, "", ports["8080/tcp"].(map[string]any)["host"])
	assert.Equal(t, "", ports["9090"].(map[string]any)["host"])
}
