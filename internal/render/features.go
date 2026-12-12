package render

import (
	"context"
	"errors"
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
// and returns its context block (activation gate plus per-feature keys).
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

// Overlay is one active feature's compose overlay: the feature's name (the
// overlay file stem) and the overlay's rendered YAML.
type Overlay struct {
	Feature string
	YAML    []byte
}

// ApplyFeatures renders one overlay per feature active on the target's
// operator+context. A feature's block presence is the activation gate; its
// `values` key fills #Values, #Project renders into the overlay's root, and
// #Service renders once per service named under #Values.services.
func ApplyFeatures(_ context.Context, root *yaml.Node, charts []Chart, features config.FeatureConfig, operator, context string) ([]Overlay, error) {
	names := make([]string, 0, len(features))
	for name := range features {
		names = append(names, name)
	}
	slices.Sort(names)

	rendered := renderedServiceNames(root)

	var overlays []Overlay
	for _, name := range names {
		fc, active := FeatureLookup(features, name, operator, context)
		if !active {
			continue
		}
		overlay, err := applyFeature(name, fc, rendered, charts)
		if err != nil {
			return nil, fmt.Errorf("feature %s: %w", name, err)
		}
		if overlay != nil {
			overlays = append(overlays, *overlay)
		}
	}
	return overlays, nil
}

// applyFeature evaluates one feature's #Feature definition. It returns nil
// when the feature renders no content.
func applyFeature(name string, fc map[string]any, rendered []string, charts []Chart) (*Overlay, error) {
	featDef, repoRoot, err := ResolveFeatureDefinition(name, charts)
	if err != nil {
		return nil, err
	}
	targets, err := declaredTargetsFromDef(featDef, fc)
	if err != nil {
		return nil, fmt.Errorf("context validation: %w (repo root: %s)", err, repoRoot)
	}

	cueCtx := cuecontext.New()
	feat := featDef
	if raw, ok := fc["values"]; ok {
		feat = featDef.FillPath(cue.ParsePath("#Values"), cueCtx.Encode(raw))
	}
	values := feat.LookupPath(cue.ParsePath("#Values"))
	if !values.Exists() {
		return nil, fmt.Errorf("feature definition has no #Values")
	}
	err = values.Validate(cue.Concrete(true))
	if err != nil {
		return nil, fmt.Errorf("invalid values: %w", err)
	}

	overlayRoot := &yaml.Node{Kind: yaml.MappingNode}

	projOut := feat.LookupPath(cue.ParsePath("#Project.out"))
	if projOut.Exists() {
		err = projOut.Validate(cue.Concrete(true))
		if err != nil {
			return nil, fmt.Errorf("evaluating #Project: %w", err)
		}
		err = mergeEvaluated(projOut, overlayRoot)
		if err != nil {
			return nil, fmt.Errorf("encoding #Project: %w", err)
		}
	}

	serviceNames, err := concreteServiceNames(feat)
	if err != nil {
		return nil, err
	}
	// A feature with only #Values (and #Project) is inert at the per-service
	// scope.
	if feat.LookupPath(cue.ParsePath("#Service")).Exists() {
		for _, svcKey := range serviceNames {
			if !slices.Contains(rendered, svcKey) {
				return nil, fmt.Errorf("no rendered service matching %q (rendered: %s)", svcKey, strings.Join(rendered, ", "))
			}
			entry := feat.LookupPath(cue.ParsePath("#Values.services." + strconv.Quote(svcKey)))
			if len(targets) > 0 {
				err = validateTargets(entry, targets)
				if err != nil {
					return nil, err
				}
				entry = normalizePayload(entry)
			}
			out := feat.FillPath(cue.ParsePath("#Service.s"), entry).LookupPath(cue.ParsePath("#Service.out"))
			err = out.Validate(cue.Concrete(true))
			if err != nil {
				return nil, fmt.Errorf("evaluating #Service for %q: %w", svcKey, err)
			}
			svcNode, err := evaluatedNode(out)
			if err != nil {
				return nil, fmt.Errorf("encoding #Service for %q: %w", svcKey, err)
			}
			if len(svcNode.Content) == 0 {
				continue
			}
			services := mappingValue(overlayRoot, "services")
			if services == nil {
				overlayRoot.Content = append(overlayRoot.Content,
					&yaml.Node{Kind: yaml.ScalarNode, Value: "services"},
					&yaml.Node{Kind: yaml.MappingNode})
				services = mappingValue(overlayRoot, "services")
			}
			services.Content = append(services.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: svcKey}, svcNode)
		}
	}

	if len(overlayRoot.Content) == 0 {
		return nil, nil
	}

	out, err := encodeYAML(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{overlayRoot}})
	if err != nil {
		return nil, err
	}
	return &Overlay{Feature: name, YAML: out}, nil
}

// concreteServiceNames lists the concrete keys under #Values.services,
// sorted, so overlay output and error messages are deterministic.
func concreteServiceNames(feat cue.Value) ([]string, error) {
	services := feat.LookupPath(cue.ParsePath("#Values.services"))
	if !services.Exists() {
		return nil, nil
	}
	iter, err := services.Fields()
	if err != nil {
		return nil, fmt.Errorf("listing #Values.services: %w", err)
	}
	var names []string
	for iter.Next() {
		names = append(names, iter.Selector().Unquoted())
	}
	slices.Sort(names)
	return names, nil
}

// validateTargets rejects payload keys that are not declared targets. A
// block declaring `targets` selects label semantics: every service payload
// key must be one of them.
func validateTargets(payload cue.Value, targets map[string]bool) error {
	iter, err := payload.Fields()
	if err != nil {
		return err
	}
	for iter.Next() {
		target := iter.Selector().Unquoted()
		if !targets[target] {
			valid := make([]string, 0, len(targets))
			for t := range targets {
				valid = append(valid, t)
			}
			slices.Sort(valid)
			return fmt.Errorf("unknown label prefix %q (declared targets: %s)", target, strings.Join(valid, ", "))
		}
	}
	return nil
}

// mergeEvaluated encodes a concrete CUE value and deep-merges it into dst.
func mergeEvaluated(v cue.Value, dst *yaml.Node) error {
	node, err := evaluatedNode(v)
	if err != nil {
		return err
	}
	mergeNodeIntoService(dst, node)
	return nil
}

// evaluatedNode encodes a concrete CUE value to a YAML mapping node.
func evaluatedNode(v cue.Value) (*yaml.Node, error) {
	raw, err := cueyaml.Encode(v)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	err = yaml.Unmarshal(raw, &doc)
	if err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("evaluated output is not a YAML mapping")
	}
	return doc.Content[0], nil
}

// declaredTargetsFromDef validates the feature context block against the
// definition's optional `context` schema, then extracts the declared target
// keys from the context's "targets" map. Targets select label semantics;
// their absence is valid.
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

// ErrFeatureNotShipped reports a feature that no chart repo in scope ships.
var ErrFeatureNotShipped = errors.New("feature not shipped by a chart repo")

// ResolveFeatureDefinition finds the #Feature definition in the first chart's
// repo that ships the feature, returning the definition and the repo root for
// error messages. Feature key = directory name under features/.
func ResolveFeatureDefinition(name string, charts []Chart) (cue.Value, string, error) {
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
	return cue.Value{}, root, fmt.Errorf("%w: no definition in chart repo %s (expected %s/%s/r<N>/feature.cue)",
		ErrFeatureNotShipped, root, shared.FeaturesDir, name)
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

// normalizePayload wraps string values as {"": val} so a label #Service
// template sees a uniform {[string]: string} shape per target.
func normalizePayload(payload cue.Value) cue.Value {
	ctx := cuecontext.New()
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
	out := ctx.CompileString(`{}`)
	for target, v := range fields {
		out = out.FillPath(cue.ParsePath(strconv.Quote(target)), v)
	}
	return out
}

// renderedServiceNames lists the services of a rendered compose document,
// sorted.
func renderedServiceNames(root *yaml.Node) []string {
	servicesNode := mappingValue(root, "services")
	if servicesNode == nil || servicesNode.Kind != yaml.MappingNode {
		return nil
	}
	names := make([]string, 0, len(servicesNode.Content)/2)
	for i := 0; i+1 < len(servicesNode.Content); i += 2 {
		names = append(names, servicesNode.Content[i].Value)
	}
	slices.Sort(names)
	return names
}

// mergeNodeIntoService deep-merges a compose fragment (mapping node) into a
// mapping node. Mappings merge recursively; scalars/sequences overwrite.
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
