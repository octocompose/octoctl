package render

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"cuelang.org/go/cue"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/octocompose/octoctl/internal/config"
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

func pdnsChart(t *testing.T) Chart {
	t.Helper()
	repo := chartsRepoDir(t)
	return Chart{Ref: "test/pdns", Dir: filepath.Join(repo, "apps", "pdns", "v5.1.5", "r1")}
}

func overlayRoot(t *testing.T, o Overlay) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	require.NoError(t, yaml.Unmarshal(o.YAML, &doc))
	require.Len(t, doc.Content, 1)
	return doc.Content[0]
}

func scalar(t *testing.T, node *yaml.Node, path ...string) string {
	t.Helper()
	for _, key := range path {
		node = requireMappingValue(t, node, key)
	}
	require.Equal(t, yaml.ScalarNode, node.Kind)
	return node.Value
}

func requireMappingValue(t *testing.T, node *yaml.Node, key string) *yaml.Node {
	t.Helper()
	node = mappingValue(node, key)
	require.NotNil(t, node, "missing key %q", key)
	return node
}

func TestFeatureLookup(t *testing.T) {
	features := config.FeatureConfig{
		"incus-templated": map[string]any{
			"incus": map[string]any{
				"local": map[string]any{
					"values": map[string]any{},
				},
			},
		},
	}

	fc, ok := FeatureLookup(features, "incus-templated", "incus", "local")
	require.True(t, ok)
	assert.Contains(t, fc, "values")

	_, ok = FeatureLookup(features, "incus-templated", "incus", "pve01")
	assert.False(t, ok)

	_, ok = FeatureLookup(features, "incus-templated", "podman", "local")
	assert.False(t, ok)

	_, ok = FeatureLookup(features, "unknown", "incus", "local")
	assert.False(t, ok)
}

func TestDeclaredTargetsFromDef(t *testing.T) {
	repo := chartsRepoDir(t)
	featDir := filepath.Join(repo, "features", "incus-templated")
	def, err := loadFeatureDefinition(featDir, "incus-templated")
	require.NoError(t, err)

	fc := map[string]any{
		"targets": map[string]any{
			"caddy-external": map[string]any{"instance": "caddy-ext"},
			"caddy-internal": map[string]any{},
		},
		"values": map[string]any{
			"services": map[string]any{"web": map[string]any{}},
		},
	}
	targets, err := declaredTargetsFromDef(def, fc)
	require.NoError(t, err)
	assert.True(t, targets["caddy-external"])
	assert.True(t, targets["caddy-internal"])
	assert.Len(t, targets, 2)

	// A block without targets is valid: it selects plain values semantics.
	targets, err = declaredTargetsFromDef(def, map[string]any{
		"values": map[string]any{"services": map[string]any{}},
	})
	require.NoError(t, err)
	assert.Empty(t, targets)
}

func TestMergeLabels(t *testing.T) {
	svc := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Value: "image"},
		{Kind: yaml.ScalarNode, Value: "nginx"},
	}}

	MergeLabels(svc, map[string]string{"caddy": "example.com"})
	labels := mappingValue(svc, "labels")
	require.NotNil(t, labels)
	assert.Equal(t, "caddy", labels.Content[0].Value)
	assert.Equal(t, "example.com", labels.Content[1].Value)

	MergeLabels(svc, map[string]string{"prom.port": "8081", "caddy": "updated.com"})
	labels = mappingValue(svc, "labels")
	assert.Len(t, labels.Content, 4)
	labelMap := map[string]string{}
	for i := 0; i+1 < len(labels.Content); i += 2 {
		labelMap[labels.Content[i].Value] = labels.Content[i+1].Value
	}
	assert.Equal(t, "updated.com", labelMap["caddy"])
	assert.Equal(t, "8081", labelMap["prom.port"])
}

func makeDocWithService(svcName string) *yaml.Node {
	return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{
		Kind: yaml.MappingNode,
		Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Value: "services"},
			{Kind: yaml.MappingNode, Content: []*yaml.Node{
				{Kind: yaml.ScalarNode, Value: svcName},
				{Kind: yaml.MappingNode, Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Value: "image"},
					{Kind: yaml.ScalarNode, Value: "app"},
				}},
			}},
		},
	}}}
}

// testNetFeature is a synthetic feature: global values drive the project
// overlay (a compose-spec ipam network), per-service values drive the
// service overlays (static attachments), and the guard rejects a static
// address without the CIDR pair. It stands in for chart-repo features so
// the overlay mechanics stay testable without a sibling repository.
const testNetFeature = `package feature

#Feature: {
	#Values: {
		subnet:  *"" | string
		gateway: *"" | string
		if subnet == "" || gateway == "" {
			services: [string]: ipv4: ""
		}
		services: [string]: {ipv4: *"" | string}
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

// featureTestRepo scaffolds a minimal chart repo: a module root shipping
// testNetFeature and one chart dir to anchor the feature lookup.
func featureTestRepo(t *testing.T) Chart {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "cue.mod"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "cue.mod", "module.cue"), []byte("module: \"example.com/testrepo\"\nlanguage: {\n\tversion: \"v0.18.0\"\n}\n"), 0o600))
	featDir := filepath.Join(root, "features", "testnet", "r1")
	require.NoError(t, os.MkdirAll(featDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(featDir, "feature.cue"), []byte(testNetFeature), 0o600))
	chartDir := filepath.Join(root, "apps", "testapp", "r1")
	require.NoError(t, os.MkdirAll(chartDir, 0o750))
	return Chart{Ref: "test/testapp", Dir: chartDir}
}

func TestApplyFeaturesInactive(t *testing.T) {
	doc := makeDocWithService("app")
	root := doc.Content[0]

	overlays, err := ApplyFeatures(context.Background(), root, nil, nil, "incus", "local")
	require.NoError(t, err)
	assert.Empty(t, overlays)

	features := config.FeatureConfig{
		"testnet": map[string]any{
			"incus": map[string]any{
				"pve01": map[string]any{"values": map[string]any{}},
			},
		},
	}
	overlays, err = ApplyFeatures(context.Background(), root, []Chart{featureTestRepo(t)}, features, "incus", "local")
	require.NoError(t, err)
	assert.Empty(t, overlays)
}

func TestApplyFeaturesProjectAndService(t *testing.T) {
	doc := makeDocWithService("web")
	root := doc.Content[0]

	features := config.FeatureConfig{
		"testnet": map[string]any{
			"incus": map[string]any{
				"local": map[string]any{
					"values": map[string]any{
						"subnet":  "10.88.4.0/24",
						"gateway": "10.88.4.1",
						"services": map[string]any{
							"web": map[string]any{
								"ipv4": "10.88.4.10",
							},
						},
					},
				},
			},
		},
	}

	overlays, err := ApplyFeatures(context.Background(), root, []Chart{featureTestRepo(t)}, features, "incus", "local")
	require.NoError(t, err)
	require.Len(t, overlays, 1)
	require.Equal(t, "testnet", overlays[0].Feature)

	overlay := overlayRoot(t, overlays[0])
	pool := ipamPool(t, overlay, "networks", "default")
	assert.Equal(t, "10.88.4.0/24", mappingValue(pool, "subnet").Value)
	assert.Equal(t, "10.88.4.1", mappingValue(pool, "gateway").Value)
	assert.Equal(t, "10.88.4.10", scalar(t, overlay, "services", "web", "networks", "default", "ipv4_address"))
}

// ipamPool returns the single ipam.config pool of the network at path.
func ipamPool(t *testing.T, node *yaml.Node, path ...string) *yaml.Node {
	t.Helper()
	for _, key := range path {
		node = requireMappingValue(t, node, key)
	}
	ipam := requireMappingValue(t, node, "ipam")
	config := requireMappingValue(t, ipam, "config")
	require.Equal(t, yaml.SequenceNode, config.Kind)
	require.Len(t, config.Content, 1)
	return config.Content[0]
}

func TestApplyFeaturesIncusTemplated(t *testing.T) {
	doc := makeDocWithService("penpot-frontend")
	root := doc.Content[0]

	features := config.FeatureConfig{
		"incus-templated": map[string]any{
			"incus": map[string]any{
				"local": map[string]any{
					"targets": map[string]any{
						"caddy-external": map[string]any{},
						"caddy-internal": map[string]any{},
					},
					"values": map[string]any{
						"services": map[string]any{
							"penpot-frontend": map[string]any{
								"caddy-external": "example.com,upstream=8080",
								"caddy-internal": map[string]any{"0.domain": "example.com"},
							},
						},
					},
				},
			},
		},
	}

	overlays, err := ApplyFeatures(context.Background(), root, []Chart{pdnsChart(t)}, features, "incus", "local")
	require.NoError(t, err)
	require.Len(t, overlays, 1)
	require.Equal(t, "incus-templated", overlays[0].Feature)

	overlay := overlayRoot(t, overlays[0])
	assert.Equal(t, "example.com,upstream=8080", scalar(t, overlay, "services", "penpot-frontend", "labels", "caddy-external"))
	assert.Equal(t, "example.com", scalar(t, overlay, "services", "penpot-frontend", "labels", "caddy-internal.0.domain"))
}

func TestApplyFeaturesUnknownService(t *testing.T) {
	doc := makeDocWithService("app")
	root := doc.Content[0]

	features := config.FeatureConfig{
		"testnet": map[string]any{
			"incus": map[string]any{
				"local": map[string]any{
					"values": map[string]any{
						"subnet":  "10.88.4.0/24",
						"gateway": "10.88.4.1",
						"services": map[string]any{
							"nonexistent": map[string]any{"ipv4": "10.88.4.11"},
						},
					},
				},
			},
		},
	}

	_, err := ApplyFeatures(context.Background(), root, []Chart{featureTestRepo(t)}, features, "incus", "local")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no rendered service matching")
	assert.Contains(t, err.Error(), "app")
}

func TestApplyFeaturesUnknownTarget(t *testing.T) {
	doc := makeDocWithService("app")
	root := doc.Content[0]

	features := config.FeatureConfig{
		"incus-templated": map[string]any{
			"incus": map[string]any{
				"local": map[string]any{
					"targets": map[string]any{
						"caddy-external": map[string]any{},
					},
					"values": map[string]any{
						"services": map[string]any{
							"app": map[string]any{"unknown-target": "val"},
						},
					},
				},
			},
		},
	}

	_, err := ApplyFeatures(context.Background(), root, []Chart{pdnsChart(t)}, features, "incus", "local")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown label prefix")
	assert.Contains(t, err.Error(), "caddy-external")
}

func TestApplyFeaturesStaticIPWithoutSubnetFails(t *testing.T) {
	doc := makeDocWithService("app")
	root := doc.Content[0]

	features := config.FeatureConfig{
		"testnet": map[string]any{
			"incus": map[string]any{
				"local": map[string]any{
					"values": map[string]any{
						"services": map[string]any{
							"app": map[string]any{"ipv4": "10.88.4.11"},
						},
					},
				},
			},
		},
	}

	_, err := ApplyFeatures(context.Background(), root, []Chart{featureTestRepo(t)}, features, "incus", "local")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid values")
	assert.Contains(t, err.Error(), "ipv4")
}

func TestApplyFeaturesMissingDefinition(t *testing.T) {
	// Point at a temp dir with no features/ tree.
	tmpDir := t.TempDir()
	doc := makeDocWithService("app")
	root := doc.Content[0]

	features := config.FeatureConfig{
		"incus-templated": map[string]any{
			"incus": map[string]any{
				"local": map[string]any{
					"values": map[string]any{
						"services": map[string]any{"app": map[string]any{}},
					},
				},
			},
		},
	}

	_, err := ApplyFeatures(context.Background(), root, []Chart{{Ref: "test/chart", Dir: tmpDir}}, features, "incus", "local")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no definition in chart repo")
}

func TestApplyFeaturesValuesOnlyIsInert(t *testing.T) {
	repo := t.TempDir()
	write := func(path string, body string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	write(filepath.Join(repo, "cue.mod", "module.cue"), "module: \"example.com/charts\"\n")
	write(filepath.Join(repo, "apps", "demo", "v1.0.0", "r1", "chart.cue"), "package demo\n\nmeta: name: \"demo\"\n")
	write(filepath.Join(repo, "features", "values-only", "r1", "feature.cue"), `package feature

#Feature: {
	#Values: {services: [string]: {ipv4: *"" | string}}
}
`)

	doc := makeDocWithService("app")
	root := doc.Content[0]

	features := config.FeatureConfig{
		"values-only": map[string]any{
			"incus": map[string]any{
				"local": map[string]any{
					"values": map[string]any{
						"services": map[string]any{"app": map[string]any{"ipv4": "10.0.0.1"}},
					},
				},
			},
		},
	}

	overlays, err := ApplyFeatures(context.Background(), root, []Chart{{Ref: "test/demo", Dir: filepath.Join(repo, "apps", "demo", "v1.0.0", "r1")}}, features, "incus", "local")
	require.NoError(t, err)
	assert.Empty(t, overlays)
}

func TestConfigMergeFeatures(t *testing.T) {
	base := config.Octoctl{
		Features: config.FeatureConfig{
			"incus-templated": map[string]any{
				"incus": map[string]any{
					"local": map[string]any{
						"targets": map[string]any{"caddy": map[string]any{"instance": "c1"}},
					},
				},
			},
		},
	}
	override := config.Octoctl{
		Features: config.FeatureConfig{
			"incus-templated": map[string]any{
				"incus": map[string]any{
					"pve01": map[string]any{
						"targets": map[string]any{"prom": map[string]any{"instance": "p1"}},
					},
				},
			},
		},
	}

	merged := config.MergeOctoctl(base, override)
	feat := merged.Features["incus-templated"].(map[string]any)
	incus := feat["incus"].(map[string]any)
	assert.Contains(t, incus, "local")
	assert.Contains(t, incus, "pve01")
}

func TestLoadFeatureDefinition(t *testing.T) {
	repo := chartsRepoDir(t)
	featDir := filepath.Join(repo, "features", "incus-templated")
	def, err := loadFeatureDefinition(featDir, "incus-templated")
	require.NoError(t, err)
	assert.True(t, def.Exists())
	assert.True(t, def.LookupPath(cue.ParsePath("#Values")).Exists())
	assert.True(t, def.LookupPath(cue.ParsePath("#Service")).Exists())
}
