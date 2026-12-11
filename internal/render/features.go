package render

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	cueyaml "cuelang.org/go/encoding/yaml"
	"go.yaml.in/yaml/v3"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/shared"
)

// FeatureLookup resolves whether a feature is active for a given operator+context
// and returns its context (map of arbitrary keys, e.g. "targets").
func FeatureLookup(features config.FeatureConfig, name, operator, context string) (map[string]any, bool) {
	feat, ok := features[name].(map[string]any)
	if !ok {
		return nil, false
	}
	ops, ok := feat[operator].(map[string]any)
	if !ok {
		return nil, false
	}
	fc, ok := ops[context].(map[string]any)
	return fc, ok
}

// ApplyFeatures iterates over all configured features. For each one active on
// the target's operator+context, it resolves the feature definition from the
// chart repo and applies the definition's generic #Merge template per service.
func ApplyFeatures(ctx context.Context, root *yaml.Node, specs []chartSpec, charts []Chart, features config.FeatureConfig, operator, context string) error {
	for name := range features {
		fc, active := FeatureLookup(features, name, operator, context)
		if !active {
			continue
		}
		if err := applyFeature(root, specs, charts, name, fc); err != nil {
			return fmt.Errorf("feature %s: %w", name, err)
		}
	}
	return nil
}

func applyFeature(root *yaml.Node, specs []chartSpec, charts []Chart, name string, fc map[string]any) error {
	featDef, repoRoot, err := resolveFeatureDefinition(name, charts)
	if err != nil {
		return err
	}
	targets, err := declaredTargetsFromDef(featDef, fc)
	if err != nil {
		return fmt.Errorf("context validation: %w (repo root: %s)", err, repoRoot)
	}
	if len(targets) == 0 {
		return fmt.Errorf("feature active but no targets declared in context (repo root: %s)", repoRoot)
	}

	servicesNode := mappingValue(root, "services")
	if servicesNode == nil {
		return nil
	}
	renderedServices := map[string]*yaml.Node{}
	for i := 0; i+1 < len(servicesNode.Content); i += 2 {
		renderedServices[servicesNode.Content[i].Value] = servicesNode.Content[i+1]
	}

	mergeDef := featDef.LookupPath(cue.ParsePath("#Merge"))
	valuesPath := cue.ParsePath(`features."` + name + `"`)
	for _, spec := range specs {
		if !spec.HasValues {
			continue
		}
		featVal := spec.Values.LookupPath(valuesPath)
		if !featVal.Exists() {
			continue
		}
		err := applyMergeForSpec(mergeDef, featVal, renderedServices, targets)
		if err != nil {
			return fmt.Errorf("chart %s: %w", spec.Ref, err)
		}
	}
	return nil
}

// declaredTargetsFromDef validates the feature context block against the
// definition's optional `context` schema, then extracts the declared target
// keys from the context's "targets" map.
func declaredTargetsFromDef(featDef cue.Value, fc map[string]any) (map[string]bool, error) {
	out := map[string]bool{}
	raw, ok := fc["targets"]
	if !ok {
		return out, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return out, nil
	}
	for k := range m {
		out[k] = true
	}

	// If the feature definition declares a context schema, validate the
	// config block against it.
	ctxSchema := featDef.LookupPath(cue.ParsePath("context"))
	if ctxSchema.Exists() {
		ctx2 := cuecontext.New()
		configVal := ctx2.Encode(fc)
		err := ctxSchema.Unify(configVal).Validate(cue.Concrete(true))
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// applyMergeForSpec walks values.features.<name>.<svc> and for each service
// evaluates the feature's #Merge with the payload, then merges the result
// into the rendered service node.
func applyMergeForSpec(mergeDef cue.Value, featVal cue.Value, services map[string]*yaml.Node, targets map[string]bool) error {
	iter, err := featVal.Fields()
	if err != nil {
		return err
	}
	for iter.Next() {
		svcKey := iter.Selector().Unquoted()
		payload := iter.Value()

		svcNode := findService(services, svcKey)
		if svcNode == nil {
			names := make([]string, 0, len(services))
			for n := range services {
				names = append(names, n)
			}
			slices.Sort(names)
			return fmt.Errorf("no rendered service matching %q (rendered: %s)", svcKey, strings.Join(names, ", "))
		}

		// Validate label root prefixes against declared targets.
		pIter, pErr := payload.Fields()
		if pErr != nil {
			return pErr
		}
		for pIter.Next() {
			target := pIter.Selector().Unquoted()
			if !targets[target] {
				valid := make([]string, 0, len(targets))
				for t := range targets {
					valid = append(valid, t)
				}
				slices.Sort(valid)
				return fmt.Errorf("unknown label prefix %q (declared targets: %s)", target, strings.Join(valid, ", "))
			}
		}

		// Evaluate #Merge with the payload. String payloads are normalized to
		// {"": val} so the CUE template sees a uniform struct shape.
		normalized := normalizePayload(payload)
		merged := mergeDef.FillPath(cue.ParsePath("payload"), normalized)
		err = merged.Validate(cue.Concrete(true))
		if err != nil {
			return fmt.Errorf("evaluating merge for service %q: %w", svcKey, err)
		}

		// Convert the merge result (minus payload) to YAML and merge into the service.
		rawYAML, err := cueyaml.Encode(merged)
		if err != nil {
			return fmt.Errorf("encoding merge for service %q: %w", svcKey, err)
		}
		var mergeDoc yaml.Node
		err = yaml.Unmarshal(rawYAML, &mergeDoc)
		if err != nil {
			return fmt.Errorf("parsing merge for service %q: %w", svcKey, err)
		}
		mergeRoot := mergeDoc.Content[0]
		// Drop the payload key — it is input, not output.
		mergeRoot = dropKey(mergeRoot, "payload")
		mergeNodeIntoService(svcNode, mergeRoot)
	}
	return nil
}

// resolveFeatureDefinition finds the #Feature definition in the first chart's
// repo that ships the feature, returning the definition and the repo root for
// error messages. Feature key = directory name under features/.
func resolveFeatureDefinition(name string, charts []Chart) (cue.Value, string, error) {
	for _, ch := range charts {
		if ch.Dir == "" {
			continue
		}
		moduleRoot := git.FindChartRepoRoot(ch.Dir)
		if moduleRoot == "" {
			continue
		}
		featDir := filepath.Join(moduleRoot, shared.FeaturesDir, name)
		def, err := loadFeatureDefinition(featDir, name)
		if err == nil {
			return def, moduleRoot, nil
		}
	}
	root := ""
	if len(charts) > 0 {
		root = git.FindChartRepoRoot(charts[0].Dir)
	}
	return cue.Value{}, root, fmt.Errorf("no definition in chart repo %s (expected %s/%s/r<N>/feature.cue)",
		root, shared.FeaturesDir, name)
}

// loadFeatureDefinition compiles the highest r<N> feature.cue under dir and
// returns its #Feature definition.
func loadFeatureDefinition(featDir string, name string) (cue.Value, error) {
	entries, err := os.ReadDir(featDir)
	if err != nil {
		return cue.Value{}, err
	}
	var revs []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "r") {
			if _, nerr := strconv.Atoi(e.Name()[1:]); nerr == nil {
				revs = append(revs, e.Name())
			}
		}
	}
	if len(revs) == 0 {
		return cue.Value{}, fmt.Errorf("no revisions in %s", featDir)
	}
	slices.SortFunc(revs, func(a, b string) int {
		na, _ := strconv.Atoi(a[1:])
		nb, _ := strconv.Atoi(b[1:])
		return na - nb
	})
	chosen := revs[len(revs)-1]

	data, err := os.ReadFile(filepath.Join(featDir, chosen, "feature.cue"))
	if err != nil {
		return cue.Value{}, err
	}
	ctx := cuecontext.New()
	val := ctx.CompileBytes(data, cue.Filename(name+"@"+chosen))
	if val.Err() != nil {
		return cue.Value{}, val.Err()
	}
	def := val.LookupPath(cue.ParsePath("#Feature"))
	if !def.Exists() {
		return cue.Value{}, fmt.Errorf("feature definition has no #Feature")
	}
	return def, nil
}

// normalizePayload wraps string values as {"": val} so the CUE #Merge
// template sees a uniform {[string]: string} shape per target.
func normalizePayload(payload cue.Value) cue.Value {
	ctx := cuecontext.New()
	// Build a new struct with normalized values.
	fields := map[string]cue.Value{}
	iter, err := payload.Fields()
	if err != nil {
		return payload
	}
	for iter.Next() {
		target := iter.Selector().Unquoted()
		val := iter.Value()
		if val.Kind() == cue.StringKind {
			s, _ := val.String()
			fields[target] = ctx.CompileString(`{"": ` + strconv.Quote(s) + `}`)
		} else {
			fields[target] = val
		}
	}
	// Build the normalized payload struct.
	out := ctx.CompileString(`{}`)
	for target, v := range fields {
		out = out.FillPath(cue.ParsePath(strconv.Quote(target)), v)
	}
	return out
}

// findService locates a rendered service by exact name, then by suffix on -/_ boundary.
func findService(services map[string]*yaml.Node, svcKey string) *yaml.Node {
	if n, ok := services[svcKey]; ok {
		return n
	}
	for name, node := range services {
		if strings.HasSuffix(name, "-"+svcKey) || strings.HasSuffix(name, "_"+svcKey) {
			return node
		}
	}
	return nil
}

// dropKey returns a copy of a mapping node without the given key.
func dropKey(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return node
	}
	out := &yaml.Node{Kind: yaml.MappingNode, Tag: node.Tag}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value != key {
			out.Content = append(out.Content, node.Content[i], node.Content[i+1])
		}
	}
	return out
}

// mergeNodeIntoService deep-merges a compose fragment (mapping node) into a
// service mapping node. Mappings merge recursively; scalars/sequences overwrite.
func mergeNodeIntoService(svc, fragment *yaml.Node) {
	if svc.Kind != yaml.MappingNode || fragment.Kind != yaml.MappingNode {
		return
	}
	existing := map[string]int{}
	for i := 0; i+1 < len(svc.Content); i += 2 {
		existing[svc.Content[i].Value] = i
	}
	for i := 0; i+1 < len(fragment.Content); i += 2 {
		key := fragment.Content[i].Value
		val := fragment.Content[i+1]
		if idx, ok := existing[key]; ok {
			existingVal := svc.Content[idx+1]
			if existingVal.Kind == yaml.MappingNode && val.Kind == yaml.MappingNode {
				mergeNodeIntoService(existingVal, val)
			} else {
				svc.Content[idx+1] = val
			}
		} else {
			svc.Content = append(svc.Content, fragment.Content[i], val)
			existing[key] = len(svc.Content) - 2
		}
	}
}

func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// MergeLabels is retained for tests that exercise label merging directly.
func MergeLabels(svcNode *yaml.Node, labels map[string]string) {
	labelsNode := mappingValue(svcNode, "labels")
	if labelsNode == nil {
		labelsNode = &yaml.Node{Kind: yaml.MappingNode}
		svcNode.Content = append(svcNode.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: "labels"}, labelsNode)
	}
	if labelsNode.Kind != yaml.MappingNode {
		return
	}
	existing := map[string]int{}
	for i := 0; i+1 < len(labelsNode.Content); i += 2 {
		existing[labelsNode.Content[i].Value] = i
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		v := labels[k]
		if idx, ok := existing[k]; ok {
			labelsNode.Content[idx+1] = &yaml.Node{Kind: yaml.ScalarNode, Value: v}
		} else {
			labelsNode.Content = append(labelsNode.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: k},
				&yaml.Node{Kind: yaml.ScalarNode, Value: v})
		}
	}
}
