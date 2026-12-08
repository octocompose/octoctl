package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
)

// validateChartExamples validates every example under <chartDir>/examples/ and
// reports one "validated example <rel-path>" line per example. If examples/
// exists but yields no example, it fails instead of passing quietly.
// expectedRef is the chart's own remote ref with its @<semver>/r<N> suffix, used
// to check deployment examples (see checkExampleChartRefs).
func validateChartExamples(ctx context.Context, eng *octo.Engine, chartDir string, expectedRef string) error {
	examples, err := render.ChartExamples(chartDir)
	if err != nil {
		return err
	}

	exDir := filepath.Join(chartDir, "examples")
	_, statErr := os.Stat(exDir)
	if statErr == nil && len(examples) == 0 {
		return fmt.Errorf("examples/ exists but no example was found under %s (expected */values.yaml or */compose.yaml)", exDir)
	}

	for _, ex := range examples {
		rel, relErr := filepath.Rel(chartDir, ex.Path)
		if relErr != nil {
			rel = ex.Path
		}
		rel = filepath.ToSlash(rel)

		err = validateChartExample(ctx, chartDir, ex, expectedRef)
		if err != nil {
			return fmt.Errorf("example %s failed validation: %w", rel, err)
		}
		_, err = fmt.Fprintf(eng.Out, "validated example %s\n", rel)
		if err != nil {
			return err
		}
	}
	return nil
}

func validateChartExample(ctx context.Context, chartDir string, ex render.ChartExample, expectedRef string) error {
	if ex.Kind == render.ExampleValues {
		return validateValuesExample(ctx, chartDir, ex)
	}
	return validateExampleWithChart(ctx, chartDir, ex.Path, expectedRef)
}

// validateValuesExample synthesizes a deployment around the example's values
// (charts: [{chart: <chartDir>, values: <file contents>}]) and renders it, so a
// bad values key fails here against this chart version's config.cue, with no
// chart ref involved.
func validateValuesExample(ctx context.Context, chartDir string, ex render.ChartExample) error {
	data, err := os.ReadFile(ex.Path)
	if err != nil {
		return fmt.Errorf("reading example %s: %w", ex.Path, err)
	}

	var buf strings.Builder
	fmt.Fprintf(&buf, "name: %s-example\n\nx-octocompose:\n  charts:\n    - chart: %s\n      values:\n", ex.Name, chartDir)
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			buf.WriteByte('\n')
			continue
		}
		buf.WriteString("        ")
		buf.WriteString(line)
		buf.WriteByte('\n')
	}

	return renderComposeBytes(ctx, []byte(buf.String()), nil)
}

// expectedChartRef computes the remote ref a version directory must be pinned
// to in its own deployment examples: <module>/<app-path>@<semver>/r<N>.
func expectedChartRef(versionDir string) (string, error) {
	ver, ok := parseTrailingVersion(versionDir)
	if !ok {
		return "", fmt.Errorf("%w: %s must end in <semver>/r<N>", git.ErrInvalidVersion, versionDir)
	}
	repoRoot := findChartRepoRoot(versionDir)
	if repoRoot == "" {
		return "", fmt.Errorf("no cue.mod/module.cue found above %s", versionDir)
	}

	appDir := filepath.Dir(filepath.Dir(versionDir))
	relApp, err := filepath.Rel(repoRoot, appDir)
	if err != nil {
		return "", err
	}
	repoMod := readCueModulePath(repoRoot)
	chartRef := strings.TrimRight(repoMod, "/") + "/" + filepath.ToSlash(relApp)
	if relApp == "." {
		chartRef = repoMod
	}
	return chartRef + "@" + ver.String(), nil
}

// checkExampleChartRefs enforces that every chart ref in a deployment example
// carries a @<semver>/r<N> suffix (bare refs are rejected) and that a ref
// pointing at the example's own chart is pinned to the directory's own version.
func checkExampleChartRefs(refs []string, expectedRef string) error {
	expected, err := git.ParseRef(expectedRef)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		parsed, err := git.ParseRef(ref)
		if err != nil {
			return fmt.Errorf("references %q: %w", ref, err)
		}
		if parsed.Version.Revision == 0 {
			return fmt.Errorf("references %s, expected %s (bare ref without @<semver>/r<N>)", ref, expectedRef)
		}
		// A ref into this example's own repo must point at this chart pinned to
		// its own version; that is what catches a stale subpath or version.
		// Refs into other repos only need a version suffix.
		if parsed.Repo == expected.Repo && (parsed.Subpath != expected.Subpath || parsed.Version != expected.Version) {
			return fmt.Errorf("references %s, expected %s", ref, expectedRef)
		}
	}
	return nil
}

// renderComposeBytes renders a compose document from memory in a temp dir.
// chartDirs maps remote chart refs to local checkouts (see render.Options.ChartDirs).
func renderComposeBytes(ctx context.Context, data []byte, chartDirs map[string]string) error {
	tmpDir, err := os.MkdirTemp("", "octoctl-example-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	tmpRoot, err := os.OpenRoot(tmpDir)
	if err != nil {
		return err
	}
	defer func() { _ = tmpRoot.Close() }()

	err = tmpRoot.WriteFile("compose.yaml", data, 0o600)
	if err != nil {
		return err
	}

	_, err = render.Build(ctx, render.Options{
		Cwd:       tmpDir,
		Target:    "default@incus",
		ChartDirs: chartDirs,
		DryRun:    true,
	})
	return err
}
