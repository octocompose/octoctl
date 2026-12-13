package initx

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"go.yaml.in/yaml/v3"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
)

// featureValues is one active feature's block in the generated compose file:
// the activation block's own keys (e.g. incus-templated's `targets`), plus
// the prompted values written under
// x-octocompose.octoctl.features.<name>.<operator>.<context>.values.
type featureValues struct {
	name        string
	block       map[string]any
	globalLines []string
	services    []serviceValues
}

// serviceValues is one chosen service's prompted per-service lines.
type serviceValues struct {
	name  string
	lines []string
}

// featureBlock is the features section of the generated compose file: one
// entry per feature with answered values, under one operator+context.
type featureBlock struct {
	operator string
	context  string
	features []featureValues
}

// hasAnswers reports whether the block carries anything worth writing: its
// own keys, or any prompted line that carries a value.
func (f featureValues) hasAnswers() bool {
	if len(f.block) > 0 {
		return true
	}
	lines := slices.Clone(f.globalLines)
	for _, s := range f.services {
		lines = append(lines, s.lines...)
	}
	return hasUncommentedLine(lines)
}

// promptFeatureValues prompts the values of every feature active on the
// target's operator+context and shipped by the chart's repo, and returns the
// block to write into the deployment's compose file. Inactive features and
// features with no answered values are left out; answers are left out rather
// than written as defaults.
func promptFeatureValues(ctx context.Context, eng *octo.Engine, op octo.Operator, target string, globalCfg config.Octoctl, chartDir string, chartVal cue.Value, valueLines []string, format string) (*featureBlock, error) {
	if len(globalCfg.Features) == 0 {
		return nil, nil
	}
	contextName, err := op.ContextName(ctx, target)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(globalCfg.Features))
	for name := range globalCfg.Features {
		names = append(names, name)
	}
	slices.Sort(names)

	block := &featureBlock{operator: op.Name(), context: contextName}
	for _, name := range names {
		fc, active := render.FeatureLookup(globalCfg.Features, name, op.Name(), contextName)
		if !active {
			continue
		}
		fv, err := promptOneFeature(eng, name, fc, chartDir, chartVal, valueLines, format)
		if err != nil {
			return nil, fmt.Errorf("feature %s: %w", name, err)
		}
		if fv != nil && fv.hasAnswers() {
			block.features = append(block.features, *fv)
		}
	}
	if len(block.features) == 0 {
		return nil, nil
	}
	return block, nil
}

// promptOneFeature prompts one feature's #Values: the global block with the
// value walker, then a per-service loop over the proposed services. It
// returns nil for a feature the chart's repo does not ship. The activation
// block's own keys are carried into the generated file unchanged.
func promptOneFeature(eng *octo.Engine, name string, fc map[string]any, chartDir string, chartVal cue.Value, valueLines []string, format string) (*featureValues, error) {
	featDef, _, err := render.ResolveFeatureDefinition(name, []render.Chart{{Ref: name, Dir: chartDir}})
	if errors.Is(err, render.ErrFeatureNotShipped) {
		// The chart's repo ships no such feature; the feature is inactive
		// for this deployment.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	fv := featureValues{name: name}
	fv.block = make(map[string]any, len(fc))
	maps.Copy(fv.block, fc)
	delete(fv.block, "values")

	valuesDef := featDef.LookupPath(cue.ParsePath("#Values"))
	if !valuesDef.Exists() {
		return &fv, nil
	}

	_, err = fmt.Fprintf(eng.Out, "\nFeature %s:\n", name)
	if err != nil {
		return nil, err
	}

	err = collectValuePrompts(eng, valuesDef, nil, 5, format, &fv.globalLines, false, map[string]string{}, nil)
	if err != nil {
		return nil, err
	}

	services, err := promptFeatureServices(eng, valuesDef, chartVal, valueLines, format)
	if err != nil {
		return nil, err
	}
	fv.services = services
	return &fv, nil
}

// promptFeatureServices proposes the services per-service values apply to
// (the chart's `candidates` when declared, otherwise every rendered service),
// asks for a multi-select with nothing preselected, and prompts the chosen
// ones' #Values.services entries.
func promptFeatureServices(eng *octo.Engine, valuesDef cue.Value, chartVal cue.Value, valueLines []string, format string) ([]serviceValues, error) {
	if !valuesDef.LookupPath(cue.ParsePath("services")).Exists() {
		return nil, nil
	}
	inst, err := filledChartInstance(chartVal, valueLines, format)
	if err != nil {
		return nil, err
	}
	proposed, err := proposedServices(inst)
	if err != nil {
		return nil, err
	}
	if len(proposed) == 0 {
		return nil, nil
	}

	_, err = fmt.Fprintf(eng.Out, "Per-service values apply to:\n")
	if err != nil {
		return nil, err
	}
	for _, s := range proposed {
		_, err = fmt.Fprintf(eng.Out, "  - %s\n", s)
		if err != nil {
			return nil, err
		}
	}
	ans, err := eng.PromptLine("Services to configure (comma-separated, or \"none\")", "")
	if err != nil {
		return nil, err
	}
	chosen, err := parseServiceSelection(ans, proposed)
	if err != nil {
		return nil, err
	}

	var out []serviceValues
	for _, svc := range chosen {
		svcPath := cue.ParsePath("services." + strconv.Quote(svc))
		svcInst := valuesDef.FillPath(svcPath, map[string]any{}).LookupPath(svcPath)
		// A per-service `volumes` pattern is pre-filled with the service's
		// mounted compose volumes so their sub-fields can be prompted.
		for _, vol := range mountedVolumes(inst, svc) {
			svcInst = svcInst.FillPath(cue.ParsePath("volumes."+strconv.Quote(vol)), map[string]any{})
		}
		var lines []string
		err = collectValuePrompts(eng, svcInst, []string{"services", svc}, 5, format, &lines, false, map[string]string{}, nil)
		if err != nil {
			return nil, err
		}
		out = append(out, serviceValues{name: svc, lines: lines})
	}
	return out, nil
}

// filledChartInstance fills the chart's values with the lines the walker or
// the --values file produced, so candidates and rendered service names
// evaluate concretely.
func filledChartInstance(chartVal cue.Value, valueLines []string, format string) (cue.Value, error) {
	if !hasUncommentedLine(valueLines) {
		return chartVal, nil
	}
	cueCtx := cuecontext.New()
	if format == "cue" {
		v := cueCtx.CompileString("values: {\n" + strings.Join(valueLines, "\n") + "\n}")
		if v.Err() != nil {
			return cue.Value{}, fmt.Errorf("parsing prompted values: %w", v.Err())
		}
		return chartVal.FillPath(cue.ParsePath("values"), v.LookupPath(cue.ParsePath("values"))), nil
	}

	var m map[string]any
	err := yaml.Unmarshal([]byte("values:\n"+strings.Join(valueLines, "\n")), &m)
	if err != nil {
		return cue.Value{}, fmt.Errorf("parsing prompted values: %w", err)
	}
	return chartVal.FillPath(cue.ParsePath("values"), cueCtx.Encode(m["values"])), nil
}

// proposedServices lists the services init proposes per-service values for:
// the chart's `candidates` when declared, otherwise every rendered service.
func proposedServices(inst cue.Value) ([]string, error) {
	candidates := inst.LookupPath(cue.ParsePath("candidates.services"))
	if candidates.Exists() {
		iter, err := candidates.List()
		if err != nil {
			return nil, fmt.Errorf("listing candidates: %w", err)
		}
		var out []string
		for iter.Next() {
			s, err := iter.Value().String()
			if err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, nil
	}

	services := inst.LookupPath(cue.ParsePath("services"))
	if !services.Exists() {
		return nil, nil
	}
	iter, err := services.Fields()
	if err != nil {
		return nil, fmt.Errorf("listing rendered services: %w", err)
	}
	var out []string
	for iter.Next() {
		out = append(out, iter.Selector().Unquoted())
	}
	slices.Sort(out)
	return out, nil
}

// parseServiceSelection parses a comma-separated service selection against
// the proposed list; "none" or a blank answer selects nothing.
func parseServiceSelection(ans string, proposed []string) ([]string, error) {
	avail := make(map[string]bool, len(proposed))
	for _, s := range proposed {
		avail[s] = true
	}

	var tokens []string
	for _, part := range strings.Split(ans, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			tokens = append(tokens, trimmed)
		}
	}
	if len(tokens) == 0 {
		return nil, nil
	}
	if slices.Contains(tokens, "none") {
		if len(tokens) > 1 {
			return nil, fmt.Errorf("cannot combine \"none\" with other services")
		}
		return nil, nil
	}

	seen := make(map[string]bool, len(tokens))
	var selected []string
	for _, tok := range tokens {
		if !avail[tok] {
			return nil, fmt.Errorf("unknown service %q (available: %s)", tok, strings.Join(proposed, ", "))
		}
		if seen[tok] {
			continue
		}
		seen[tok] = true
		selected = append(selected, tok)
	}
	return selected, nil
}

// mountedVolumes lists the named compose volumes a rendered service mounts;
// bind-mount sources and anonymous volumes are not volumes a feature can
// annotate.
func mountedVolumes(inst cue.Value, svc string) []string {
	vols := inst.LookupPath(cue.ParsePath("services." + strconv.Quote(svc) + ".volumes"))
	if !vols.Exists() {
		return nil
	}
	iter, err := vols.List()
	if err != nil {
		return nil
	}
	var out []string
	for iter.Next() {
		el := iter.Value()
		name := ""
		if el.Kind() == cue.StringKind {
			s, _ := el.String()
			name, _, _ = strings.Cut(s, ":")
		} else {
			src := el.LookupPath(cue.ParsePath("source"))
			if src.Exists() {
				name, _ = src.String()
			}
		}
		if name != "" && inst.LookupPath(cue.ParsePath("volumes."+strconv.Quote(name))).Exists() {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}
