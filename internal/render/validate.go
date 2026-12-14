package render

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"go.yaml.in/yaml/v3"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/shared"
)

// ReadCueModulePath returns the module path declared in repoRoot's cue.mod/module.cue ("" when unreadable).
func ReadCueModulePath(repoRoot string) string {
	root, err := os.OpenRoot(repoRoot)
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()

	data, err := root.ReadFile(filepath.Join(shared.CueModDir, "module.cue"))
	if err != nil {
		return ""
	}
	val := cuecontext.New().CompileBytes(data)
	mod, _ := val.LookupPath(cue.ParsePath("module")).String()
	return mod
}

// ValidateChartDir validates a chart dir's base CUE package plus each extension
// against it, over the files the given runtime extensions leave in.
func ValidateChartDir(dir string, runtimeExtensions []string) error {
	cueCtx := cuecontext.New()
	baseVal, err := LoadChartDir(cueCtx, dir, "", nil, runtimeExtensions)
	if err != nil {
		return err
	}
	err = baseVal.Validate()
	if err != nil {
		return err
	}

	discovered, err := DiscoverExtensions(dir)
	if err != nil {
		return err
	}

	avail := make(map[string]bool, len(discovered))
	for _, ext := range discovered {
		avail[ext] = true
	}

	metaExts := baseVal.LookupPath(cue.MakePath(cue.Str("meta"), cue.Str("extensions")))
	if metaExts.Exists() {
		iter, err := metaExts.Fields(cue.Optional(true))
		if err != nil {
			return fmt.Errorf("inspecting meta.extensions in %s: %w", dir, err)
		}
		for iter.Next() {
			extName := iter.Selector().Unquoted()
			if !avail[extName] {
				return fmt.Errorf("meta.extensions references %w %q in %s", ErrUnknownExtension, extName, dir)
			}
		}
	}

	for _, ext := range discovered {
		extVal, loadErr := LoadChartDir(cueCtx, dir, "", []string{ext}, runtimeExtensions)
		if loadErr != nil {
			return fmt.Errorf("validating extension %q: %w", ext, loadErr)
		}
		err = extVal.Validate()
		if err != nil {
			return fmt.Errorf("validating extension %q: %w", ext, err)
		}
	}

	return nil
}

// ValidateChartExamples validates every example under <chartDir>/examples/ and
// reports one "validated example <rel-path>" line per example. If examples/
// exists but yields no example, it fails instead of passing quietly.
// expectedRef is the chart's own remote ref with its @<semver>/r<N> suffix, used
// to check deployment examples (see checkExampleChartRefs).
func ValidateChartExamples(ctx context.Context, out io.Writer, chartDir string, expectedRef string) error {
	examples, err := ChartExamples(chartDir)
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
		_, err = fmt.Fprintf(out, "validated example %s\n", rel)
		if err != nil {
			return err
		}
	}
	return nil
}

func validateChartExample(ctx context.Context, chartDir string, ex ChartExample, expectedRef string) error {
	if ex.Kind == ExampleValues {
		return ValidateValuesExample(ctx, chartDir, ex)
	}
	return validateExampleWithChart(ctx, chartDir, ex.Path, expectedRef)
}

// ValidateValuesExample synthesizes a deployment around the example's values
// (charts: [{chart: <chartDir>, values: <file contents>}]) and renders it, so a
// bad values key fails here against this chart version's config.cue, with no
// chart ref involved.
func ValidateValuesExample(ctx context.Context, chartDir string, ex ChartExample) error {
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

// validateExampleWithChart renders a deployment example with its chart refs
// mapped to the local chart dir, after checking them against expectedRef (the
// chart's own pinned remote ref) so a stale or unpinned ref string fails here
// instead of being silently bypassed by the local render.
func validateExampleWithChart(ctx context.Context, chartDir string, exampleFile string, expectedRef string) error {
	data, err := os.ReadFile(exampleFile)
	if err != nil {
		return fmt.Errorf("reading example %s: %w", exampleFile, err)
	}

	var doc struct {
		XOcto struct {
			Charts []struct {
				Chart string `yaml:"chart"`
			} `yaml:"charts"`
		} `yaml:"x-octocompose"`
	}
	err = yaml.Unmarshal(data, &doc)
	if err != nil {
		return fmt.Errorf("parsing example %s: %w", exampleFile, err)
	}

	var refs []string
	chartDirs := make(map[string]string, len(doc.XOcto.Charts))
	for _, c := range doc.XOcto.Charts {
		refs = append(refs, c.Chart)
		chartDirs[c.Chart] = chartDir
	}

	err = checkExampleChartRefs(refs, expectedRef)
	if err != nil {
		return err
	}

	return renderComposeBytes(ctx, data, chartDirs)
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
// chartDirs maps remote chart refs to local checkouts (see Options.ChartDirs).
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

	_, err = Build(ctx, Options{
		Cwd:       tmpDir,
		Target:    "default@incus",
		ChartDirs: chartDirs,
		DryRun:    true,
	})
	return err
}
