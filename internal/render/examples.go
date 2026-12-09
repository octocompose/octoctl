package render

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ExampleKind classifies a chart example by how it is consumed.
type ExampleKind int

const (
	// ExampleValues is examples/<name>/values.yaml: chart values only, no chart ref.
	ExampleValues ExampleKind = iota
	// ExampleDeployment is an examples/<name>/compose.yaml: a full deployment
	// document carrying its own chart ref(s).
	ExampleDeployment
)

// ChartExample describes one example discovered under <chartDir>/examples/.
type ChartExample struct {
	Name string // example label used in messages ("default", "advanced")
	Kind ExampleKind
	Path string // absolute path to the example file
}

// ChartExamples discovers examples under <chartDir>/examples/. Accepted layouts,
// one level of nesting only:
//
//   - examples/<name>/values.yaml        -> values example
//   - examples/<name>/compose.yaml       -> deployment example
//
// Results are sorted by name. A missing or empty examples/ directory yields an
// empty result without error; the caller decides how loudly to report that.
// Duplicate names (both files in one directory) and a nested directory holding
// neither file are errors naming the offending paths. Extra sibling files
// (including stray *.yaml files) are ignored.
func ChartExamples(chartDir string) ([]ChartExample, error) {
	exRoot := filepath.Join(chartDir, "examples")
	entries, err := os.ReadDir(exRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading examples dir %s: %w", exRoot, err)
	}

	var examples []ChartExample
	seen := make(map[string]string)
	add := func(name string, kind ExampleKind, path string) error {
		prev, dup := seen[name]
		if dup {
			return fmt.Errorf("duplicate example name %q: %s and %s", name, prev, path)
		}
		seen[name] = path
		examples = append(examples, ChartExample{Name: name, Kind: kind, Path: path})
		return nil
	}

	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") || !entry.IsDir() {
			continue
		}
		full := filepath.Join(exRoot, entry.Name())

		valuesPath := filepath.Join(full, "values.yaml")
		composePath := filepath.Join(full, "compose.yaml")
		hasValues := fileExists(valuesPath)
		hasCompose := fileExists(composePath)
		switch {
		case hasValues && hasCompose:
			return nil, fmt.Errorf("example directory %s holds both values.yaml and compose.yaml", full)
		case hasValues:
			err = add(entry.Name(), ExampleValues, valuesPath)
		case hasCompose:
			err = add(entry.Name(), ExampleDeployment, composePath)
		default:
			return nil, fmt.Errorf("example directory %s holds neither values.yaml nor compose.yaml", full)
		}
		if err != nil {
			return nil, err
		}
	}

	slices.SortFunc(examples, func(a, b ChartExample) int {
		return strings.Compare(a.Name, b.Name)
	})
	return examples, nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
