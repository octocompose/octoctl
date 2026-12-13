package render

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"cuelang.org/go/cue"
	cueyaml "cuelang.org/go/encoding/yaml"
	"go.yaml.in/yaml/v3"
)

// phaseNames are the lifecycle phases, in the order a deployment runs them.
var phaseNames = []string{
	"pre-install", "post-install",
	"pre-upgrade", "post-upgrade",
	"pre-rollback", "post-rollback",
	"pre-delete", "post-delete",
	"test",
}

// Step is one resolved lifecycle step, in the order its phase runs it.
type Step struct {
	Phase   string
	Address string
	Service string
}

// lifecycle is one lifecycle declaration: a chart instance's, or the
// deployment's when owner is empty.
type lifecycle struct {
	owner string
	value cue.Value
}

// phaseRun is one phase's ordered steps.
type phaseRun struct {
	name  string
	steps []stepRef
}

// stepRef is one step of a phase: the address it is declared under and its
// fragment.
type stepRef struct {
	address string
	value   cue.Value
}

// collectPhases resolves every declaration against the nine phase names, chart
// instances first in declaration order then the deployment's, and drops the
// addresses the deployment skips.
func collectPhases(decls []lifecycle, skip []string) ([]phaseRun, []Step, error) {
	registry := make(map[string]stepRef)
	for _, d := range decls {
		stepsVal := d.value.LookupPath(cue.ParsePath("steps"))
		if !stepsVal.Exists() {
			continue
		}

		iter, err := stepsVal.Fields(cue.Optional(true))
		if err != nil {
			return nil, nil, fmt.Errorf("reading lifecycle steps of %s: %w", declaredBy(d), err)
		}

		for iter.Next() {
			ref := stepRef{address: stepAddress(d, iter.Selector().Unquoted()), value: iter.Value()}
			_, dup := registry[ref.address]
			if dup {
				return nil, nil, fmt.Errorf("step %s is declared twice", ref.address)
			}

			err = checkStep(ref)
			if err != nil {
				return nil, nil, err
			}

			registry[ref.address] = ref
		}
	}

	skipped := make(map[string]bool, len(skip))
	for _, address := range skip {
		skipped[address] = true
	}

	runs := make([]phaseRun, 0, len(phaseNames))
	var steps []Step
	for _, phase := range phaseNames {
		run := phaseRun{name: phase}
		runsThisPhase := make(map[string]bool)
		for _, d := range decls {
			names, err := runList(d.value, phase)
			if err != nil {
				return nil, nil, fmt.Errorf("reading lifecycle run of %s: %w", declaredBy(d), err)
			}

			for _, name := range names {
				address := name
				if !strings.Contains(name, "/") {
					address = stepAddress(d, name)
				}

				ref, ok := registry[address]
				if !ok {
					return nil, nil, fmt.Errorf("phase %s lists step %s, which nothing declares", phase, address)
				}

				if runsThisPhase[address] {
					return nil, nil, fmt.Errorf("phase %s runs step %s twice", phase, address)
				}

				runsThisPhase[address] = true

				if skipped[address] {
					continue
				}

				run.steps = append(run.steps, ref)
				steps = append(steps, Step{Phase: phase, Address: address, Service: fmt.Sprintf("%s-%d", phase, len(run.steps))})
			}
		}

		runs = append(runs, run)
	}

	return runs, steps, nil
}

// declaredBy names a declaration's owner for error messages.
func declaredBy(d lifecycle) string {
	if d.owner == "" {
		return "the deployment"
	}

	return "chart " + d.owner
}

// stepAddress namespaces a step name under its owner; a deployment's steps stay
// bare.
func stepAddress(d lifecycle, name string) string {
	if d.owner == "" {
		return name
	}

	return d.owner + "/" + name
}

// runList returns the step names one declaration lists for a phase.
func runList(v cue.Value, phase string) ([]string, error) {
	if !v.Exists() {
		return nil, nil
	}

	listVal := v.LookupPath(cue.MakePath(cue.Str("run"), cue.Str(phase)))
	if !listVal.Exists() {
		return nil, nil
	}

	iter, err := listVal.List()
	if err != nil {
		return nil, err
	}

	var names []string
	for iter.Next() {
		name, err := iter.Value().String()
		if err != nil {
			return nil, err
		}

		names = append(names, name)
	}

	return names, nil
}

// checkStep rejects a step that does not say what container to run.
func checkStep(ref stepRef) error {
	image := ref.value.LookupPath(cue.ParsePath("image")).Exists()
	volumes := ref.value.LookupPath(cue.ParsePath("volumes")).Exists()
	service := ref.value.LookupPath(cue.ParsePath("service")).Exists()

	switch {
	case service && (image || volumes):
		return fmt.Errorf("step %s declares service beside image or volumes; keep one", ref.address)
	case service:
		return nil
	case !image || !volumes:
		return fmt.Errorf("step %s needs image and volumes, or a service to inherit them from", ref.address)
	}

	return nil
}

// skipList returns the addresses a deployment lists as skipped.
func skipList(xOcto cue.Value) ([]string, error) {
	if !xOcto.Exists() {
		return nil, nil
	}

	skipVal := xOcto.LookupPath(cue.MakePath(cue.Str("skip")))
	if !skipVal.Exists() {
		return nil, nil
	}

	iter, err := skipVal.List()
	if err != nil {
		return nil, fmt.Errorf("reading x-octocompose.skip: %w", err)
	}

	var addresses []string
	for iter.Next() {
		address, err := iter.Value().String()
		if err != nil {
			return nil, fmt.Errorf("reading x-octocompose.skip: %w", err)
		}

		addresses = append(addresses, address)
	}

	return addresses, nil
}

// chartLifecycle reads one chart instance's lifecycle declaration, named for the
// address its steps answer to.
func chartLifecycle(inst cue.Value, ref string) (lifecycle, error) {
	name := ref
	nameVal := inst.LookupPath(cue.ParsePath("meta.name"))
	if nameVal.Exists() {
		declared, err := nameVal.String()
		if err != nil {
			return lifecycle{}, fmt.Errorf("reading meta.name of chart %s: %w", ref, err)
		}

		if declared != "" {
			name = declared
		}
	}

	// x-octocompose is the deployment's block. A chart declaring one of these
	// there passes the shared schema and would be read by nobody.
	xOcto := inst.LookupPath(cue.MakePath(cue.Str("x-octocompose")))
	for _, field := range []string{"lifecycle", "skip"} {
		if !xOcto.LookupPath(cue.MakePath(cue.Str(field))).Exists() {
			continue
		}

		return lifecycle{}, fmt.Errorf("chart %s declares x-octocompose.%s; declare it at the chart's top level instead", name, field)
	}

	return lifecycle{owner: name, value: inst.LookupPath(cue.ParsePath("lifecycle"))}, nil
}

// writePhases writes one Compose file per non-empty phase into dir/octo_phases.
func writePhases(dir string, runs []phaseRun, services *yaml.Node) error {
	nonEmpty := make([]phaseRun, 0, len(runs))
	for _, run := range runs {
		if len(run.steps) > 0 {
			nonEmpty = append(nonEmpty, run)
		}
	}

	if len(nonEmpty) == 0 {
		return nil
	}

	phaseDir := filepath.Join(dir, "octo_phases")
	err := os.MkdirAll(phaseDir, 0o750)
	if err != nil {
		return fmt.Errorf("creating phase dir %s: %w", phaseDir, err)
	}

	for _, run := range nonEmpty {
		data, err := phaseYAML(run, services)
		if err != nil {
			return err
		}

		path := filepath.Join(phaseDir, run.name+".yaml")
		err = atomicWriteFile(path, data, 0o644)
		if err != nil {
			return fmt.Errorf("writing %s: %w", path, err)
		}
	}

	return nil
}

// phaseYAML encodes one phase as a Compose file holding only its step services.
func phaseYAML(run phaseRun, services *yaml.Node) ([]byte, error) {
	svcMap := &yaml.Node{Kind: yaml.MappingNode}
	for i, ref := range run.steps {
		service, err := stepService(ref, services)
		if err != nil {
			return nil, err
		}

		svcMap.Content = append(svcMap.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: fmt.Sprintf("%s-%d", run.name, i+1)},
			service)
	}

	doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{
		Kind: yaml.MappingNode,
		Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "services"},
			svcMap,
		},
	}}}

	return encodeYAML(doc)
}

// stepService turns one step fragment into a Compose service, resolving the
// service it inherits from and pinning its restart policy.
func stepService(ref stepRef, services *yaml.Node) (*yaml.Node, error) {
	encoded, err := cueyaml.Encode(ref.value)
	if err != nil {
		return nil, fmt.Errorf("encoding step %s: %w", ref.address, err)
	}

	var doc yaml.Node
	err = yaml.Unmarshal(encoded, &doc)
	if err != nil {
		return nil, fmt.Errorf("parsing step %s: %w", ref.address, err)
	}

	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("step %s is not a YAML mapping", ref.address)
	}

	service := doc.Content[0]
	inherited := mapValue(service, "service")
	if inherited != nil {
		from := mapValue(services, inherited.Value)
		if from == nil {
			return nil, fmt.Errorf("step %s runs as service %q, which the deployment does not define", ref.address, inherited.Value)
		}

		for _, key := range []string{"image", "volumes"} {
			if v := mapValue(from, key); v != nil {
				setMapNode(service, key, v)
			}
		}

		deleteMapKey(service, "service")
	}

	setMapScalar(service, "restart", "no")

	return service, nil
}
