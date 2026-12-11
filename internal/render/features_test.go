package render

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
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

func TestFeatureLookup(t *testing.T) {
	features := config.FeatureConfig{
		"incus-templated": map[string]any{
			"incus": map[string]any{
				"local": map[string]any{
					"targets": map[string]any{
						"caddy-external": map[string]any{"instance": "caddy-ext"},
					},
				},
			},
		},
	}

	fc, ok := FeatureLookup(features, "incus-templated", "incus", "local")
	require.True(t, ok)
	assert.Contains(t, fc, "targets")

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
	}
	targets, err := declaredTargetsFromDef(def, fc)
	require.NoError(t, err)
	assert.True(t, targets["caddy-external"])
	assert.True(t, targets["caddy-internal"])
	assert.Len(t, targets, 2)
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

func activeFeatures() config.FeatureConfig {
	return config.FeatureConfig{
		"incus-templated": map[string]any{
			"incus": map[string]any{
				"local": map[string]any{
					"targets": map[string]any{
						"caddy-external": map[string]any{"instance": "caddy-ext"},
					},
				},
			},
		},
	}
}

func TestApplyFeaturesInactive(t *testing.T) {
	doc := makeDocWithService("app")
	root := doc.Content[0]

	err := ApplyFeatures(context.Background(), root, nil, nil, nil, "incus", "local")
	require.NoError(t, err)

	features := config.FeatureConfig{
		"incus-templated": map[string]any{
			"incus": map[string]any{
				"pve01": map[string]any{"targets": map[string]any{"caddy": map[string]any{}}},
			},
		},
	}
	err = ApplyFeatures(context.Background(), root, nil, nil, features, "incus", "local")
	require.NoError(t, err)

	svc := mappingValue(mappingValue(root, "services"), "app")
	assert.Nil(t, mappingValue(svc, "labels"))
}

func TestApplyFeaturesActive(t *testing.T) {
	repo := chartsRepoDir(t)
	doc := makeDocWithService("penpot-frontend")
	root := doc.Content[0]

	ctx := cuecontext.New()
	specs := []chartSpec{{
		Ref: "test/chart",
		Values: ctx.CompileString(`{
			features: "incus-templated": frontend: "caddy-external": "example.com,upstream=8080"
		}`),
		HasValues: true,
	}}
	charts := []Chart{{Ref: "test/chart", Dir: filepath.Join(repo, "apps", "penpot", "v2.19.5", "r2")}}

	err := ApplyFeatures(context.Background(), root, specs, charts, activeFeatures(), "incus", "local")
	require.NoError(t, err)

	svc := mappingValue(mappingValue(root, "services"), "penpot-frontend")
	labels := mappingValue(svc, "labels")
	require.NotNil(t, labels)
	labelMap := map[string]string{}
	for i := 0; i+1 < len(labels.Content); i += 2 {
		labelMap[labels.Content[i].Value] = labels.Content[i+1].Value
	}
	assert.Equal(t, "example.com,upstream=8080", labelMap["caddy-external"])
}

func TestApplyFeaturesActiveStruct(t *testing.T) {
	repo := chartsRepoDir(t)
	doc := makeDocWithService("penpot-frontend")
	root := doc.Content[0]

	ctx := cuecontext.New()
	specs := []chartSpec{{
		Ref: "test/chart",
		Values: ctx.CompileString(`{
			features: "incus-templated": frontend: "caddy-external": {"0.domain": "example.com", "0.upstream": "8080"}
		}`),
		HasValues: true,
	}}
	charts := []Chart{{Ref: "test/chart", Dir: filepath.Join(repo, "apps", "penpot", "v2.19.5", "r2")}}

	features := config.FeatureConfig{
		"incus-templated": map[string]any{
			"incus": map[string]any{
				"local": map[string]any{
					"targets": map[string]any{
						"caddy-external": map[string]any{},
					},
				},
			},
		},
	}

	err := ApplyFeatures(context.Background(), root, specs, charts, features, "incus", "local")
	require.NoError(t, err)

	svc := mappingValue(mappingValue(root, "services"), "penpot-frontend")
	labels := mappingValue(svc, "labels")
	require.NotNil(t, labels)
	labelMap := map[string]string{}
	for i := 0; i+1 < len(labels.Content); i += 2 {
		labelMap[labels.Content[i].Value] = labels.Content[i+1].Value
	}
	assert.Equal(t, "example.com", labelMap["caddy-external.0.domain"])
	assert.Equal(t, "8080", labelMap["caddy-external.0.upstream"])
}

func TestApplyFeaturesMissingDefinition(t *testing.T) {
	// Point at a temp dir with no features/ tree.
	tmpDir := t.TempDir()
	doc := makeDocWithService("app")
	root := doc.Content[0]

	ctx := cuecontext.New()
	specs := []chartSpec{{
		Ref: "test/chart",
		Values: ctx.CompileString(`{
			features: "incus-templated": app: "caddy-external": "val"
		}`),
		HasValues: true,
	}}
	charts := []Chart{{Ref: "test/chart", Dir: tmpDir}}

	err := ApplyFeatures(context.Background(), root, specs, charts, activeFeatures(), "incus", "local")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no definition in chart repo")
}

func TestApplyFeaturesUnknownTarget(t *testing.T) {
	repo := chartsRepoDir(t)
	doc := makeDocWithService("app")
	root := doc.Content[0]

	ctx := cuecontext.New()
	specs := []chartSpec{{
		Ref: "test/chart",
		Values: ctx.CompileString(`{
			features: "incus-templated": app: "unknown-target": "val"
		}`),
		HasValues: true,
	}}
	charts := []Chart{{Ref: "test/chart", Dir: filepath.Join(repo, "apps", "penpot", "v2.19.5", "r2")}}

	err := ApplyFeatures(context.Background(), root, specs, charts, activeFeatures(), "incus", "local")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown label prefix")
	assert.Contains(t, err.Error(), "caddy-external")
}

func TestApplyFeaturesUnknownService(t *testing.T) {
	repo := chartsRepoDir(t)
	doc := makeDocWithService("app")
	root := doc.Content[0]

	ctx := cuecontext.New()
	specs := []chartSpec{{
		Ref: "test/chart",
		Values: ctx.CompileString(`{
			features: "incus-templated": nonexistent: "caddy-external": "val"
		}`),
		HasValues: true,
	}}
	charts := []Chart{{Ref: "test/chart", Dir: filepath.Join(repo, "apps", "penpot", "v2.19.5", "r2")}}

	err := ApplyFeatures(context.Background(), root, specs, charts, activeFeatures(), "incus", "local")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no rendered service matching")
}

func TestFindService(t *testing.T) {
	services := map[string]*yaml.Node{
		"penpot-frontend": {},
		"penpot-backend":  {},
		"app":             {},
	}
	assert.NotNil(t, findService(services, "app"))
	assert.NotNil(t, findService(services, "frontend"))
	assert.NotNil(t, findService(services, "penpot-backend"))
	assert.Nil(t, findService(services, "nonexistent"))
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
	assert.True(t, def.LookupPath(cue.ParsePath("#Merge")).Exists())
}
