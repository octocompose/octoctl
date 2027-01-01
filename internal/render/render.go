package render

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/octocompose/octoctl/internal/shared"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/load"
	"cuelang.org/go/cue/parser"
	cueyaml "cuelang.org/go/encoding/yaml"
	"filippo.io/age"
	"go.yaml.in/yaml/v3"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/builds"
	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/schema"
	"github.com/octocompose/octoctl/internal/secrets"
)

// ErrInvalidTarget reports a target string not in "<name>@<operator>" format.
var ErrInvalidTarget = errors.New("invalid target format")

// ErrRemoteChart reports a non-local chart reference that is not pinned locally.
var ErrRemoteChart = errors.New("remote chart reference requires local checkout")

// ErrUnknownExtension reports a chart extension name not found under extensions/.
var ErrUnknownExtension = errors.New("unknown chart extension")

// ErrSecretSourceConflict reports a secret declaring both file and environment sources.
var ErrSecretSourceConflict = errors.New("secret declares both file and environment sources")

// ErrSecretOutsideDeployment reports a secret file path that resolves outside the deployment, into a protected directory, or behind a symlink.
var ErrSecretOutsideDeployment = secrets.ErrOutsideDeployment

// ErrDiagnostics reports a chart whose diagnostics carry errors or refuse
// the target operator.
var ErrDiagnostics = errors.New("chart diagnostics carry errors")

// Options configures a render.Build invocation.
type Options struct {
	Cwd              string
	Target           string
	GlobalConfigPath string
	CacheDir         string
	// ContextResolver returns the operator's connection context for feature
	// gating. Nil means no features are active.
	ContextResolver func(ctx context.Context, target string) (string, error)
	// ChartDirs overrides the checkout directory per chart ref (preflight renders).
	ChartDirs       map[string]string
	IdentityOptions *secrets.IdentityOptions
	// RuntimeExtensions names the extensions the running octoctl was built
	// with; charts read them through octoctl.extensions and @hasExtension.
	RuntimeExtensions []string
	// Manual marks the render as a manual run (octo upgrade --force), making the
	// "manual" when-predicate true.
	Manual bool
	// StepContexts carries per-chart version context keyed by raw chart ref
	// (octo upgrade steps); unlisted charts have no version context.
	StepContexts map[string]shared.StepContext
	// BuildDir is an existing directory to write the build under; empty means
	// the live builds/<target> dir, which is repaired before the write.
	BuildDir string
	DryRun   bool
}

// Chart describes one chart instance resolved during render.
type Chart struct {
	Ref     string
	Local   bool
	Repo    string
	Subpath string
	Dir     string
}

// Result holds the rendered Compose project name, YAML output, output file path,
// feature overlay paths, decrypted environment secrets, and the lifecycle steps
// the deployment declares.
type Result struct {
	Project     string
	ComposeFile string
	// BuildDir is the target dir the build was written under, empty on dry run.
	BuildDir string
	// Overlays are the rendered feature overlay paths, sorted by feature
	// name; the engine receives them after ComposeFile as additional -f
	// files.
	Overlays []string
	YAML     []byte
	Charts   []Chart
	Octoctl  config.Octoctl
	// Phases are the resolved lifecycle steps, in phase order then run order.
	Phases []Step
	// EnvSecrets maps environment variable names to decrypted plaintext of managed
	// secrets declared with `environment:`; nil on dry-run builds.
	EnvSecrets   map[string]string
	Warnings     []string
	Deprecations []string
	Info         []string
}

// chartSpec is one parsed x-octocompose.charts entry.
type chartSpec struct {
	Ref        string
	Extensions []string
	Values     cue.Value
	HasValues  bool
}

// composeKeys are the top-level Compose keys lifted out of each chart fragment.
var composeKeys = []string{"services", "models", "networks", "volumes", "secrets", "configs", "jobs"}

type secretArtifact struct {
	name string
	data []byte
}

// Build evaluates user config, optional chart, registry rewrites, and secrets into Compose YAML.
func Build(ctx context.Context, opts Options) (Result, error) {
	err := ctx.Err()
	if err != nil {
		return Result{}, err
	}

	targetName, operator, ok := strings.Cut(opts.Target, "@")
	if !ok || targetName == "" || operator == "" {
		return Result{}, fmt.Errorf("%w: %q (expected <name>@<operator>)", ErrInvalidTarget, opts.Target)
	}
	if opts.Cwd == "" {
		return Result{}, fmt.Errorf("deployment directory is required")
	}

	cwd, err := filepath.Abs(opts.Cwd)
	if err != nil {
		return Result{}, fmt.Errorf("resolving cwd %s: %w", opts.Cwd, err)
	}

	globalOctoctl, err := config.LoadGlobal(opts.GlobalConfigPath)
	if err != nil {
		return Result{}, err
	}

	cueCtx := cuecontext.New()
	v1Val, err := schema.V1(cueCtx)
	if err != nil {
		return Result{}, err
	}

	userVal, err := loadUserCompose(cueCtx, cwd, targetName, operator)
	if err != nil {
		return Result{}, err
	}

	deploy, err := extractXTopLevel(cueCtx, v1Val, userVal)
	specs := deploy.specs
	if err != nil {
		return Result{}, err
	}

	effectiveOctoctl := config.MergeOctoctl(globalOctoctl, deploy.octoctl)

	chartDef := v1Val.LookupPath(cue.MakePath(cue.Def("Chart")))
	unified := chartDef
	var chartInfos []Chart
	var warnings, deprecations, info []string
	decls := make([]lifecycle, 0, len(specs)+1)
	if len(specs) > 0 {
		loaded, loadErr := loadCharts(ctx, cueCtx, cwd, opts.Target, specs, operator, opts.CacheDir, opts.ChartDirs, effectiveOctoctl.Repos.Rewrite, opts.RuntimeExtensions)
		if loadErr != nil {
			return Result{}, loadErr
		}
		fragments := make([]cue.Value, len(loaded))
		for i, lc := range loaded {
			inst := chartDef.Unify(lc.val)
			if lc.spec.HasValues {
				inst = inst.FillPath(cue.ParsePath("values"), lc.spec.Values)
			}
			inst = inst.FillPath(cue.ParsePath("octoctl.extensions"), opts.RuntimeExtensions)
			err = inst.Validate(cue.Concrete(true))
			if err != nil {
				return Result{}, fmt.Errorf("validating chart instance %s: %w", lc.spec.Ref, err)
			}

			decl, err := chartLifecycle(inst, lc.spec.Ref)
			if err != nil {
				return Result{}, err
			}

			decls = append(decls, decl)
			chartErrs, w, d, inf, refuses := CollectMessages(inst)
			reason, ok := refuses[operator]
			if ok {
				return Result{}, fmt.Errorf("%w: chart %s refuses %s: %s", ErrDiagnostics, lc.spec.Ref, operator, reason)
			}
			if len(chartErrs) > 0 {
				return Result{}, fmt.Errorf("%w: chart %s: %s", ErrDiagnostics, lc.spec.Ref, strings.Join(chartErrs, "; "))
			}
			warnings = appendUnique(warnings, w)
			deprecations = appendUnique(deprecations, d)
			info = appendUnique(info, inf)
			fragments[i] = liftCompose(cueCtx, inst)
			chartInfos = append(chartInfos, lc.info)
		}
		err = checkDuplicateNames(specs, fragments)
		if err != nil {
			return Result{}, err
		}
		for _, fragment := range fragments {
			unified = unified.Unify(fragment)
		}
	}
	unified = unified.Unify(deploy.clean)

	decls = append(decls, lifecycle{value: deploy.xOcto.LookupPath(cue.MakePath(cue.Str("lifecycle")))})
	skip, err := skipList(deploy.xOcto)
	if err != nil {
		return Result{}, err
	}

	runs, steps, err := collectPhases(decls, skip, PhaseContext{
		Manual:       opts.Manual,
		StepContexts: opts.StepContexts,
	})
	if err != nil {
		return Result{}, err
	}

	err = unified.Validate(cue.Concrete(true))
	if err != nil {
		return Result{}, fmt.Errorf("validating compose config: %w", err)
	}

	rawYAML, err := cueyaml.Encode(unified)
	if err != nil {
		return Result{}, fmt.Errorf("encoding evaluated compose YAML: %w", err)
	}

	var doc yaml.Node
	err = yaml.Unmarshal(rawYAML, &doc)
	if err != nil {
		return Result{}, fmt.Errorf("parsing evaluated YAML: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return Result{}, fmt.Errorf("evaluated compose output is not a YAML mapping")
	}

	root := doc.Content[0]
	project := ensureProjectName(root, filepath.Base(cwd))

	rewriteServiceImages(root, effectiveOctoctl.Registries.Rewrite)
	normalizeHostPaths(root, cwd)
	defaultManagedSecretFiles(root)

	var overlays []Overlay
	if opts.ContextResolver != nil && len(effectiveOctoctl.Features) > 0 {
		contextName, ctxErr := opts.ContextResolver(ctx, opts.Target)
		if ctxErr != nil {
			return Result{}, fmt.Errorf("resolving operator context: %w", ctxErr)
		}
		overlays, err = ApplyFeatures(ctx, root, chartInfos, effectiveOctoctl.Features, operator, contextName)
		if err != nil {
			return Result{}, err
		}
	}

	var materialized []secretArtifact
	var envSecrets map[string]string
	if !opts.DryRun {
		materialized, envSecrets, err = resolveAndReadSecrets(root, cwd, opts.Target, effectiveOctoctl.Age.Identities, opts.IdentityOptions)
		if err != nil {
			return Result{}, err
		}
	}

	stripAuthoringKeys(root)

	outYAML, err := encodeYAML(&doc)
	if err != nil {
		return Result{}, err
	}

	// Base plus overlays, merged in memory: what `config show` prints and
	// what the Compose Spec check validates. The files are the artifact;
	// the engine merges them itself.
	mergedYAML := outYAML
	if len(overlays) > 0 {
		mergedYAML, err = mergeOverlays(outYAML, overlays)
		if err != nil {
			return Result{}, err
		}
	}

	err = validateComposeSpec(cueCtx, v1Val, mergedYAML)
	if err != nil {
		return Result{}, fmt.Errorf("validating rendered compose.yaml against Compose Spec: %w", err)
	}

	if opts.DryRun {
		return Result{
			Project:      project,
			YAML:         mergedYAML,
			Charts:       chartInfos,
			Octoctl:      effectiveOctoctl,
			Phases:       steps,
			Warnings:     warnings,
			Deprecations: deprecations,
			Info:         info,
		}, nil
	}

	buildDir := opts.BuildDir
	if buildDir == "" {
		buildDir = builds.Path(cwd, opts.Target)

		l, lockErr := builds.Lock(ctx, cwd, opts.Target)
		if lockErr != nil {
			return Result{}, lockErr
		}
		defer func() { _ = l.Release() }()

		err = builds.Recover(cwd, opts.Target)
		if err != nil {
			return Result{}, err
		}
	}

	composePath, overlayPaths, err := writeBuildOutput(buildDir, buildOutput{
		project:     project,
		composeYAML: outYAML,
		artifacts:   materialized,
		overlays:    overlays,
		runs:        runs,
		services:    mapValue(root, "services"),
		cwd:         cwd,
		rewrites:    effectiveOctoctl.Registries.Rewrite,
	})
	if err != nil {
		return Result{}, err
	}

	return Result{
		Project:      project,
		ComposeFile:  composePath,
		BuildDir:     buildDir,
		Overlays:     overlayPaths,
		YAML:         mergedYAML,
		Charts:       chartInfos,
		Octoctl:      effectiveOctoctl,
		Phases:       steps,
		EnvSecrets:   envSecrets,
		Warnings:     warnings,
		Deprecations: deprecations,
		Info:         info,
	}, nil
}

// mergeOverlays deep-merges the feature overlays into a copy of the rendered
// base compose YAML. The result is for inspection and validation only - the
// engine receives the files and merges them itself.
func mergeOverlays(baseYAML []byte, overlays []Overlay) ([]byte, error) {
	var doc yaml.Node
	err := yaml.Unmarshal(baseYAML, &doc)
	if err != nil {
		return nil, fmt.Errorf("parsing rendered compose.yaml: %w", err)
	}
	for _, o := range overlays {
		var overlayDoc yaml.Node
		err = yaml.Unmarshal(o.YAML, &overlayDoc)
		if err != nil {
			return nil, fmt.Errorf("parsing overlay %s: %w", o.Feature, err)
		}
		if len(overlayDoc.Content) == 0 || overlayDoc.Content[0].Kind != yaml.MappingNode {
			return nil, fmt.Errorf("overlay %s is not a YAML mapping", o.Feature)
		}
		mergeNodeIntoService(doc.Content[0], overlayDoc.Content[0])
	}
	return encodeYAML(&doc)
}

func loadUserCompose(cueCtx *cue.Context, cwd string, targetName string, operator string) (cue.Value, error) {
	in, err := config.Discover(cwd, operator)
	if err != nil {
		return cue.Value{}, err
	}

	if in.Format == config.FormatYAML {
		data, err := config.LoadYAML(in.BaseFile, in.OverlayFile)
		if err != nil {
			return cue.Value{}, err
		}

		file, err := cueyaml.Extract(in.BaseFile, data)
		if err != nil {
			return cue.Value{}, fmt.Errorf("parsing %s: %w", in.BaseFile, err)
		}

		val := cueCtx.BuildFile(file)
		err = val.Err()
		if err != nil {
			return cue.Value{}, fmt.Errorf("building %s: %w", in.BaseFile, err)
		}

		return val, nil
	}

	userFiles, err := dirCUEFiles(cwd)
	if err != nil {
		return cue.Value{}, fmt.Errorf("listing compose.cue files in %s: %w", cwd, err)
	}
	insts := load.Instances([]string{"."}, &load.Config{
		Dir:  cwd,
		Tags: activeTags(userFiles, targetName, operator),
	})
	if len(insts) == 0 {
		return cue.Value{}, fmt.Errorf("loading compose.cue in %s: no instances found", cwd)
	}
	err = insts[0].Err
	if err != nil {
		return cue.Value{}, fmt.Errorf("loading compose.cue in %s: %w", cwd, err)
	}

	val := cueCtx.BuildInstance(insts[0])
	err = val.Err()
	if err != nil {
		return cue.Value{}, fmt.Errorf("building compose.cue in %s: %w", cwd, err)
	}

	return val, nil
}

// topLevel is the parsed x-octocompose block: the charts list, the deployment
// octoctl config, the lifecycle declaration, and the user value without it.
type topLevel struct {
	specs   []chartSpec
	octoctl config.Octoctl
	xOcto   cue.Value
	clean   cue.Value
}

// extractXTopLevel pulls the x-octocompose block out of the user compose value.
// Legacy chart/values/extensions keys are rejected with a migration message.
func extractXTopLevel(cueCtx *cue.Context, v1Val cue.Value, userVal cue.Value) (topLevel, error) {
	var out topLevel

	xOcto := userVal.LookupPath(cue.MakePath(cue.Str("x-octocompose")))
	out.xOcto = xOcto
	if xOcto.Exists() {
		for _, field := range []string{"chart", "values", "extensions"} {
			if xOcto.LookupPath(cue.MakePath(cue.Str(field))).Exists() {
				return topLevel{}, legacyXOctoFieldErr(field)
			}
		}

		xTopDef := v1Val.LookupPath(cue.MakePath(cue.Def("XTopLevel")))
		err := xTopDef.Unify(xOcto).Validate(cue.Concrete(true))
		if err != nil {
			return topLevel{}, fmt.Errorf("validating x-octocompose: %w", err)
		}

		chartsVal := xOcto.LookupPath(cue.MakePath(cue.Str("charts")))
		if chartsVal.Exists() {
			iter, err := chartsVal.List()
			if err != nil {
				return topLevel{}, fmt.Errorf("reading x-octocompose.charts: %w", err)
			}
			for iter.Next() {
				el := iter.Value()
				ref, err := el.LookupPath(cue.ParsePath("chart")).String()
				if err != nil {
					return topLevel{}, fmt.Errorf("reading x-octocompose.charts entry chart: %w", err)
				}
				spec := chartSpec{Ref: ref}

				extVal := el.LookupPath(cue.ParsePath("extensions"))
				if extVal.Exists() {
					extIter, err := extVal.List()
					if err != nil {
						return topLevel{}, fmt.Errorf("reading x-octocompose.charts entry extensions: %w", err)
					}
					for extIter.Next() {
						s, err := extIter.Value().String()
						if err != nil {
							return topLevel{}, fmt.Errorf("reading x-octocompose.charts entry extension: %w", err)
						}
						spec.Extensions = append(spec.Extensions, s)
					}
				}

				v := el.LookupPath(cue.ParsePath("values"))
				if v.Exists() {
					spec.Values = v
					spec.HasValues = true
				}

				out.specs = append(out.specs, spec)
			}
		}

		octoctlVal := xOcto.LookupPath(cue.MakePath(cue.Str("octoctl")))
		if octoctlVal.Exists() {
			encoded, err := cueyaml.Encode(octoctlVal)
			if err != nil {
				return topLevel{}, fmt.Errorf("encoding x-octocompose.octoctl: %w", err)
			}
			err = yaml.Unmarshal(encoded, &out.octoctl)
			if err != nil {
				return topLevel{}, fmt.Errorf("parsing x-octocompose.octoctl: %w", err)
			}
		}
	}

	clean := cueCtx.CompileString("{}")
	iter, err := userVal.Fields(cue.Optional(true))
	if err != nil {
		return topLevel{}, fmt.Errorf("inspecting compose fields: %w", err)
	}

	for iter.Next() {
		sel := iter.Selector()
		if sel.Unquoted() == "x-octocompose" {
			continue
		}
		clean = clean.FillPath(cue.MakePath(sel), iter.Value())
	}

	out.clean = clean

	return out, nil
}

// legacyXOctoFieldErr explains how to move a removed x-octocompose.<field> key
// into the charts list form.
func legacyXOctoFieldErr(field string) error {
	if field == "chart" {
		return fmt.Errorf("x-octocompose.chart was replaced by x-octocompose.charts; wrap the entry:\n  x-octocompose:\n    charts:\n      - chart: <chart-ref>\n        values: {...}")
	}
	return fmt.Errorf("x-octocompose.%s was replaced by per-chart %s under x-octocompose.charts; move it:\n  x-octocompose:\n    charts:\n      - chart: <chart-ref>\n        %s: {...}", field, field, field)
}

// liftCompose copies the Compose top-level keys out of an evaluated chart
// instance, dropping meta, values, name, version, include, and x-octocompose.
func liftCompose(cueCtx *cue.Context, val cue.Value) cue.Value {
	lifted := cueCtx.CompileString("{}")
	for _, key := range composeKeys {
		v := val.LookupPath(cue.ParsePath(key))
		if v.Exists() {
			lifted = lifted.FillPath(cue.ParsePath(key), v)
		}
	}

	return lifted
}

// checkDuplicateNames rejects a Compose key defined by two chart instances,
// even when both definitions are identical: CUE's conflict messages name
// field paths but not charts, so the error names both refs.
func checkDuplicateNames(specs []chartSpec, fragments []cue.Value) error {
	for _, key := range composeKeys {
		seen := make(map[string]int)
		for i, fragment := range fragments {
			v := fragment.LookupPath(cue.ParsePath(key))
			if !v.Exists() {
				continue
			}
			iter, err := v.Fields(cue.Optional(true))
			if err != nil {
				return fmt.Errorf("inspecting chart %s %s: %w", specs[i].Ref, key, err)
			}
			for iter.Next() {
				name := iter.Selector().Unquoted()
				j, ok := seen[name]
				if ok {
					return fmt.Errorf("charts[%d] (%s) and charts[%d] (%s) both define %s %q",
						j, specs[j].Ref, i, specs[i].Ref, strings.TrimSuffix(key, "s"), name)
				}
				seen[name] = i
			}
		}
	}

	return nil
}

// loadedChart pairs a parsed chart spec with its evaluated CUE value and resolved identity.
type loadedChart struct {
	spec chartSpec
	info Chart
	val  cue.Value
}

// loadCharts evaluates every chart instance in declaration order. Local refs
// and ChartDirs overrides load directly; remote refs are grouped by repo so
// octogit.Sync, octogit.Verify, and octogit.Checkout each run once per repo.
func loadCharts(
	ctx context.Context,
	cueCtx *cue.Context,
	cwd string,
	target string,
	specs []chartSpec,
	operator string,
	cacheDir string,
	chartDirs map[string]string,
	repoRewrites map[string]string,
	runtimeExtensions []string,
) ([]loadedChart, error) {
	out := make([]loadedChart, len(specs))

	type remoteSpec struct {
		idx      int
		ref      shared.Ref
		ver      shared.Version
		chartRel string
	}
	byRepo := make(map[string][]remoteSpec)
	var repoOrder []string

	for i, spec := range specs {
		dir, ok := chartDirs[spec.Ref]
		if ok {
			val, err := LoadChartDir(cueCtx, dir, operator, spec.Extensions, runtimeExtensions)
			if err != nil {
				return nil, err
			}
			out[i] = loadedChart{spec: spec, info: Chart{Ref: spec.Ref, Local: true, Dir: dir}, val: val}
			continue
		}

		if isLocalRef(spec.Ref) {
			chartDir := spec.Ref
			if !filepath.IsAbs(chartDir) {
				chartDir = filepath.Join(cwd, spec.Ref)
			}
			chartDir = filepath.Clean(chartDir)
			val, err := LoadChartDir(cueCtx, chartDir, operator, spec.Extensions, runtimeExtensions)
			if err != nil {
				return nil, err
			}
			out[i] = loadedChart{spec: spec, info: Chart{Ref: spec.Ref, Local: true, Dir: chartDir}, val: val}
			continue
		}

		ref, err := shared.ResolvePinnedRef(ctx, cwd, spec.Ref, repoRewrites)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrRemoteChart, err)
		}
		_, ok = byRepo[ref.Repo]
		if !ok {
			repoOrder = append(repoOrder, ref.Repo)
		}
		byRepo[ref.Repo] = append(byRepo[ref.Repo], remoteSpec{idx: i, ref: ref})
	}

	if len(repoOrder) > 0 {
		var err error
		if cacheDir == "" {
			cacheDir, err = octogit.DefaultCacheDir()
			if err != nil {
				return nil, err
			}
		}

		for _, repo := range repoOrder {
			group := byRepo[repo]

			pin, err := shared.ReadSourcePin(cwd, repo)
			if err != nil {
				if errors.Is(err, shared.ErrNotFound) {
					return nil, fmt.Errorf("%w: %s (not pinned under octocompose/sources/)", ErrRemoteChart, group[0].ref.Repo)
				}
				return nil, err
			}

			for j, rs := range group {
				// A bare ref (empty subpath) resolves into the vendor namespace octo/.
				subpath := rs.ref.Subpath
				if subpath == "" {
					subpath = shared.ModuleRootPrefix
				}
				ver := rs.ref.Version
				if ver.Semver == "" || ver.Revision < 1 {
					ver, err = shared.ReadTargetVersion(cwd, target, repo, subpath)
					if err != nil {
						if errors.Is(err, shared.ErrNotFound) {
							return nil, fmt.Errorf("%w: %s (no pinned version for target %s)", ErrRemoteChart, specs[rs.idx].Ref, target)
						}
						return nil, err
					}
				}
				chartRel := subpath + "/" + ver.String()
				rs.ver = ver
				rs.chartRel = chartRel
				group[j] = rs
			}

			repoDir := octogit.RepoCacheDir(cacheDir, repo)
			if !octogit.HasCommit(ctx, repoDir, pin.Revision) {
				cloneURL := pin.URL
				rewritten := shared.RewriteRepo(repo, repoRewrites)
				if rewritten != repo {
					cloneURL = shared.ResolveCloneURL(repo, repoRewrites)
				}
				repoDir, _, _, err = octogit.Sync(ctx, cacheDir, repo, cloneURL, pin.Branch)
				if err != nil {
					return nil, err
				}
			}

			modPrefix, err := shared.DetectModuleRoot(ctx, repoDir, pin.Revision)
			if err != nil {
				return nil, fmt.Errorf("detecting module root in %s: %w", repo, err)
			}

			cfg := octogit.Config{Dir: repoDir, Prefix: modPrefix}
			res, err := octogit.Verify(ctx, cfg, "", pin.Revision)
			if err != nil {
				return nil, fmt.Errorf("verifying pinned chart repo %s: %w", repo, err)
			}
			if res.Commit.SHA != pin.Revision || res.Pin != pin.SignersHash {
				return nil, fmt.Errorf("pin mismatch for %s@%s: got (%s, %s), want (%s, %s)",
					repo, shared.ShortRev(pin.Revision), shared.ShortRev(res.Commit.SHA), res.Pin,
					shared.ShortRev(pin.Revision), pin.SignersHash)
			}

			err = octogit.Checkout(ctx, repoDir, pin.Revision)
			if err != nil {
				return nil, err
			}

			for _, rs := range group {
				dir := filepath.Join(repoDir, filepath.FromSlash(rs.chartRel))
				val, err := LoadChartDir(cueCtx, dir, operator, specs[rs.idx].Extensions, runtimeExtensions)
				if err != nil {
					return nil, err
				}
				out[rs.idx] = loadedChart{
					spec: specs[rs.idx],
					info: Chart{Ref: specs[rs.idx].Ref, Repo: repo, Subpath: rs.ref.Subpath, Dir: dir},
					val:  val,
				}
			}
		}
	}

	for _, lc := range out {
		nested := lc.val.LookupPath(cue.MakePath(cue.Str("x-octocompose"), cue.Str("charts")))
		if nested.Exists() {
			return nil, fmt.Errorf("chart %s must not define x-octocompose.charts: a chart is not a stack", lc.spec.Ref)
		}
	}

	return out, nil
}

// isLocalRef reports whether a chart reference is a local path rather than a Git ref.
func isLocalRef(chartRef string) bool {
	return chartRef == "." || chartRef == ".." ||
		strings.HasPrefix(chartRef, "./") || strings.HasPrefix(chartRef, "../") ||
		filepath.IsAbs(chartRef)
}

// DiscoverExtensions returns sorted slash-separated extension names found under <chartDir>/extensions/.
func DiscoverExtensions(chartDir string) ([]string, error) {
	extRoot := filepath.Join(chartDir, "extensions")
	info, err := os.Stat(extRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("checking extensions dir %s: %w", extRoot, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("extensions path %s is not a directory", extRoot)
	}

	var discovered []string
	err = filepath.WalkDir(extRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() {
			return nil
		}
		if p == extRoot {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return filepath.SkipDir
		}

		files, err := dirCUEFiles(p)
		if err != nil {
			return err
		}
		if len(files) > 0 {
			rel, err := filepath.Rel(extRoot, p)
			if err != nil {
				return err
			}
			discovered = append(discovered, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("discovering extensions in %s: %w", extRoot, err)
	}

	slices.Sort(discovered)
	return discovered, nil
}

// LoadChartDir loads a chart directory and any enabled extensions in a single
// CUE instance, leaving out files gated on a runtime extension octoctl lacks.
func LoadChartDir(cueCtx *cue.Context, chartDir string, operator string, extensions []string, runtimeExtensions []string) (cue.Value, error) {
	var loadArgs []string
	var tagFiles []string

	seenFiles := make(map[string]bool)
	addDir := func(relDir string) error {
		absDir := chartDir
		if relDir != "" {
			absDir = filepath.Join(chartDir, filepath.FromSlash(relDir))
		}
		files, err := dirCUEFiles(absDir)
		if err != nil {
			return err
		}
		for _, abs := range files {
			rel, err := filepath.Rel(chartDir, abs)
			if err != nil {
				return err
			}
			if seenFiles[rel] {
				continue
			}
			seenFiles[rel] = true
			gated, err := gatedFile(abs, runtimeExtensions)
			if err != nil {
				return err
			}
			if gated {
				continue
			}
			loadArgs = append(loadArgs, rel)
			tagFiles = append(tagFiles, abs)
		}
		return nil
	}

	err := addDir("")
	if err != nil {
		return cue.Value{}, fmt.Errorf("loading chart %s: %w", chartDir, err)
	}

	if len(extensions) > 0 {
		discovered, err := DiscoverExtensions(chartDir)
		if err != nil {
			return cue.Value{}, err
		}

		avail := make(map[string]bool, len(discovered))
		for _, d := range discovered {
			avail[d] = true
		}

		seenExt := make(map[string]bool, len(extensions))
		for _, ext := range extensions {
			if seenExt[ext] {
				return cue.Value{}, fmt.Errorf("duplicate extension %q", ext)
			}
			seenExt[ext] = true
			if !avail[ext] {
				if len(discovered) == 0 {
					return cue.Value{}, fmt.Errorf("%w %q (chart defines no extensions)", ErrUnknownExtension, ext)
				}
				return cue.Value{}, fmt.Errorf("%w %q (available: %s)", ErrUnknownExtension, ext, strings.Join(discovered, ", "))
			}
		}

		err = addDir("extensions")
		if err != nil {
			return cue.Value{}, fmt.Errorf("loading chart %s: %w", chartDir, err)
		}

		for _, ext := range extensions {
			cur := "extensions"
			for _, part := range strings.Split(ext, "/") {
				cur = path.Join(cur, part)
				err = addDir(cur)
				if err != nil {
					return cue.Value{}, fmt.Errorf("loading chart %s: %w", chartDir, err)
				}
			}
		}
	}

	if len(loadArgs) == 0 {
		return cue.Value{}, fmt.Errorf("loading chart %s: no CUE file to load", chartDir)
	}

	insts := load.Instances(loadArgs, &load.Config{
		Dir:  chartDir,
		Tags: activeTags(tagFiles, operator),
	})
	if len(insts) == 0 {
		return cue.Value{}, fmt.Errorf("loading chart %s: no CUE instances found", chartDir)
	}
	if insts[0].Err != nil {
		return cue.Value{}, fmt.Errorf("loading chart %s: %w", chartDir, insts[0].Err)
	}

	val := cueCtx.BuildInstance(insts[0])
	err = val.Err()
	if err != nil {
		return cue.Value{}, fmt.Errorf("building chart %s: %w", chartDir, err)
	}

	return val, nil
}

// hasExtensionAttr is the file attribute a chart gates a whole file on.
const hasExtensionAttr = "hasExtension"

// gatedFile reports whether path must stay out of the instance: its
// @hasExtension attributes name extensions this binary was not built with.
func gatedFile(path string, runtimeExtensions []string) (bool, error) {
	file, err := parser.ParseFile(path, nil)
	if err != nil {
		return false, err
	}

	// A file attribute sits in file.Decls; CUE cannot drop a field, so the
	// same attribute on one is a chart error rather than a silent no-op.
	fileAttrs := make(map[*ast.Attribute]bool, len(file.Decls))
	for _, decl := range file.Decls {
		attr, ok := decl.(*ast.Attribute)
		if ok {
			fileAttrs[attr] = true
		}
	}

	built := make(map[string]bool, len(runtimeExtensions))
	for _, name := range runtimeExtensions {
		built[name] = true
	}

	var gated bool
	var attrsErr error
	ast.Walk(file, func(n ast.Node) bool {
		attr, ok := n.(*ast.Attribute)
		if !ok {
			return true
		}
		key, body := attr.Split()
		if key != hasExtensionAttr {
			return true
		}
		if !fileAttrs[attr] {
			attrsErr = fmt.Errorf("%s: @%s gates a whole file, not a field", path, hasExtensionAttr)
			return false
		}
		name, err := strconv.Unquote(strings.TrimSpace(body))
		if err != nil {
			attrsErr = fmt.Errorf("%s: @%s(%s): %w", path, hasExtensionAttr, body, err)
			return false
		}
		if !built[name] {
			gated = true
		}
		return true
	}, nil)
	if attrsErr != nil {
		return false, attrsErr
	}

	return gated, nil
}

func dirCUEFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	var files []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".cue" ||
			strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
			strings.HasSuffix(name, "_test.cue") {
			continue
		}
		files = append(files, filepath.Join(dir, name))
	}
	return files, nil
}

// activeTags returns the subset of candidates referenced by @if/@tag attributes in files.
// CUE's cue/load rejects any passed tag not referenced in at least one file.
func activeTags(files []string, candidates ...string) []string {
	referenced := make(map[string]bool)
	for _, p := range files {
		file, err := parser.ParseFile(p, nil)
		if err != nil {
			continue
		}

		ast.Walk(file, func(n ast.Node) bool {
			attr, ok := n.(*ast.Attribute)
			if !ok {
				return true
			}
			key, body := attr.Split()
			if key != "if" && key != "tag" {
				return true
			}
			for _, tok := range strings.FieldsFunc(body, func(r rune) bool {
				return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-'
			}) {
				referenced[tok] = true
			}
			return true
		}, nil)
	}

	var out []string
	seen := make(map[string]bool, len(candidates))
	for _, tag := range candidates {
		if tag == "" || seen[tag] || !referenced[tag] {
			continue
		}
		seen[tag] = true
		out = append(out, tag)
	}

	return out
}

func ensureProjectName(root *yaml.Node, fallback string) string {
	node := mapValue(root, "name")
	if node != nil && node.Kind == yaml.ScalarNode && strings.TrimSpace(node.Value) != "" {
		return node.Value
	}

	setMapScalar(root, "name", fallback)
	return fallback
}

func rewriteServiceImages(root *yaml.Node, rules map[string]string) {
	if len(rules) == 0 {
		return
	}

	services := mapValue(root, "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return
	}

	for i := 0; i+1 < len(services.Content); i += 2 {
		svc := services.Content[i+1]
		if svc.Kind != yaml.MappingNode {
			continue
		}

		xOcto := mapValue(svc, "x-octocompose")
		if xOcto != nil && xOcto.Kind == yaml.MappingNode {
			rw := mapValue(xOcto, "registry-rewrite")
			if rw != nil && rw.Kind == yaml.ScalarNode && rw.Value == "false" {
				continue
			}
		}

		img := mapValue(svc, "image")
		if img == nil || img.Kind != yaml.ScalarNode || img.Value == "" {
			continue
		}

		img.Value = config.RewriteImage(img.Value, rules)
	}
}

func normalizeHostPaths(root *yaml.Node, cwd string) {
	services := mapValue(root, "services")
	if services != nil && services.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(services.Content); i += 2 {
			svc := services.Content[i+1]
			if svc.Kind != yaml.MappingNode {
				continue
			}

			normalizeVolumes(mapValue(svc, "volumes"), cwd)
			normalizeEnvFile(mapValue(svc, "env_file"), cwd)
			normalizeBuild(mapValue(svc, "build"), cwd)
			normalizeEnvFile(mapValue(svc, "label_file"), cwd)
			normalizeScalarPath(mapValue(mapValue(svc, "extends"), "file"), cwd)
			watch := mapValue(mapValue(svc, "develop"), "watch")
			if watch != nil && watch.Kind == yaml.SequenceNode {
				for _, rule := range watch.Content {
					normalizeScalarPath(mapValue(rule, "path"), cwd)
				}
			}
		}
	}

	configs := mapValue(root, "configs")
	if configs != nil && configs.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(configs.Content); i += 2 {
			cfg := configs.Content[i+1]
			if cfg.Kind != yaml.MappingNode {
				continue
			}
			fileNode := mapValue(cfg, "file")
			if fileNode != nil && fileNode.Kind == yaml.ScalarNode {
				fileNode.Value = resolveRelativePath(cwd, fileNode.Value)
			}
		}
	}
}

func normalizeVolumes(node *yaml.Node, cwd string) {
	if node == nil || node.Kind != yaml.SequenceNode {
		return
	}

	for _, item := range node.Content {
		switch item.Kind {
		case yaml.ScalarNode:
			src, rest, ok := strings.Cut(item.Value, ":")
			if ok && isRelativeHostPath(src) {
				item.Value = filepath.Join(cwd, src) + ":" + rest
			}
		case yaml.MappingNode:
			srcNode := mapValue(item, "source")
			if srcNode == nil || srcNode.Kind != yaml.ScalarNode || srcNode.Value == "" {
				continue
			}
			typeNode := mapValue(item, "type")
			isBind := typeNode != nil && typeNode.Kind == yaml.ScalarNode && typeNode.Value == "bind"
			if isBind || isRelativeHostPath(srcNode.Value) {
				srcNode.Value = resolveRelativePath(cwd, srcNode.Value)
			}
		default:
		}
	}
}

func normalizeEnvFile(node *yaml.Node, cwd string) {
	if node == nil {
		return
	}

	switch node.Kind {
	case yaml.ScalarNode:
		node.Value = resolveRelativePath(cwd, node.Value)
	case yaml.SequenceNode:
		for _, item := range node.Content {
			switch item.Kind {
			case yaml.ScalarNode:
				item.Value = resolveRelativePath(cwd, item.Value)
			case yaml.MappingNode:
				pathNode := mapValue(item, "path")
				if pathNode != nil && pathNode.Kind == yaml.ScalarNode {
					pathNode.Value = resolveRelativePath(cwd, pathNode.Value)
				}
			default:
			}
		}
	default:
	}
}

func normalizeBuild(node *yaml.Node, cwd string) {
	if node == nil {
		return
	}

	switch node.Kind {
	case yaml.ScalarNode:
		node.Value = resolveBuildContext(cwd, node.Value)
	case yaml.MappingNode:
		ctxNode := mapValue(node, "context")
		if ctxNode != nil && ctxNode.Kind == yaml.ScalarNode {
			ctxNode.Value = resolveBuildContext(cwd, ctxNode.Value)
		}

		extra := mapValue(node, "additional_contexts")
		if extra == nil {
			return
		}
		switch extra.Kind {
		case yaml.MappingNode:
			for i := 1; i < len(extra.Content); i += 2 {
				if extra.Content[i].Kind == yaml.ScalarNode {
					extra.Content[i].Value = resolveBuildContext(cwd, extra.Content[i].Value)
				}
			}
		case yaml.SequenceNode:
			for _, item := range extra.Content {
				name, source, ok := strings.Cut(item.Value, "=")
				if ok {
					item.Value = name + "=" + resolveBuildContext(cwd, source)
				}
			}
		default:
		}
	default:
	}
}

func normalizeScalarPath(node *yaml.Node, cwd string) {
	if node != nil && node.Kind == yaml.ScalarNode {
		node.Value = resolveRelativePath(cwd, node.Value)
	}
}

// resolveBuildContext is resolveRelativePath for build contexts, which can also
// name a git repository, another service or an image.
func resolveBuildContext(cwd string, source string) string {
	for _, prefix := range []string{"git@", "github.com/", "service:", "target:", "docker-image:"} {
		if strings.HasPrefix(source, prefix) {
			return source
		}
	}

	return resolveRelativePath(cwd, source)
}

func isRelativeHostPath(p string) bool {
	return p == "." || p == ".." || strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../")
}

// resolveRelativePath leaves what the engine expands itself (~ and variables).
func resolveRelativePath(cwd string, p string) string {
	if p == "" || filepath.IsAbs(p) || strings.Contains(p, "://") ||
		p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "$") {
		return p
	}

	return filepath.Join(cwd, p)
}

// defaultManagedSecretFiles fills file: ./octocompose/secrets/<name> on any
// managed secret (carrying x-octocompose) that declares neither file,
// environment, nor external, so charts never have to repeat the default path.
func defaultManagedSecretFiles(root *yaml.Node) {
	secretsNode := mapValue(root, "secrets")
	if secretsNode == nil || secretsNode.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(secretsNode.Content); i += 2 {
		name := secretsNode.Content[i].Value
		sec := secretsNode.Content[i+1]
		if sec.Kind != yaml.MappingNode || isExternalSecret(sec) {
			continue
		}
		if mapValue(sec, "x-octocompose") == nil {
			continue
		}
		fileNode := mapValue(sec, "file")
		envNode := mapValue(sec, "environment")
		hasFile := fileNode != nil && fileNode.Kind == yaml.ScalarNode && fileNode.Value != ""
		hasEnv := envNode != nil && envNode.Kind == yaml.ScalarNode && envNode.Value != ""
		if hasFile || hasEnv {
			continue
		}
		sec.Content = append(sec.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "file"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "./octocompose/secrets/" + name},
		)
	}
}

func resolveAndReadSecrets(
	root *yaml.Node,
	cwd string,
	target string,
	configIdentityFiles []string,
	identityOverride *secrets.IdentityOptions,
) ([]secretArtifact, map[string]string, error) {
	secretsNode := mapValue(root, "secrets")
	if secretsNode == nil || secretsNode.Kind != yaml.MappingNode {
		return nil, nil, nil
	}

	var identities []age.Identity
	identitiesLoaded := false
	var artifacts []secretArtifact
	var envSecrets map[string]string

	for i := 0; i+1 < len(secretsNode.Content); i += 2 {
		name := secretsNode.Content[i].Value
		sec := secretsNode.Content[i+1]
		if sec.Kind != yaml.MappingNode {
			continue
		}

		if isExternalSecret(sec) {
			continue
		}

		fileNode := mapValue(sec, "file")
		envNode := mapValue(sec, "environment")
		hasFile := fileNode != nil && fileNode.Kind == yaml.ScalarNode && fileNode.Value != ""
		hasEnv := envNode != nil && envNode.Kind == yaml.ScalarNode && envNode.Value != ""

		if hasFile && hasEnv {
			return nil, nil, fmt.Errorf("%w: secret %s", ErrSecretSourceConflict, name)
		}
		if !hasFile && !hasEnv {
			continue
		}

		secretPath := ""
		if hasFile {
			secretPath = fileNode.Value
		} else {
			// Unmanaged environment: secrets are read from the user's shell by
			// the operator; only managed ones keep encrypted material on disk.
			if mapValue(sec, "x-octocompose") == nil {
				continue
			}
			secretPath = "octocompose/secrets/" + name
		}

		err := secrets.EnsureInsideDeployment(cwd, secretPath)
		if err != nil {
			return nil, nil, fmt.Errorf("secret %s: %w", name, err)
		}

		resolved, err := secrets.Resolve(cwd, target, secretPath)
		if err != nil {
			return nil, nil, fmt.Errorf("resolving secret %s: %w", name, err)
		}

		err = secrets.EnsureInsideDeployment(cwd, resolved.Path)
		if err != nil {
			return nil, nil, fmt.Errorf("secret %s: %w", name, err)
		}

		if resolved.Encrypted && !identitiesLoaded {
			idOpts := secrets.DefaultIdentityOptions(configIdentityFiles)
			if identityOverride != nil {
				idOpts = *identityOverride
			}
			identities, err = secrets.LoadIdentities(idOpts)
			if err != nil {
				return nil, nil, fmt.Errorf("loading age identities: %w", err)
			}
			identitiesLoaded = true
		}

		plain, err := secrets.ReadSecret(resolved, identities)
		if err != nil {
			return nil, nil, fmt.Errorf("reading secret %s: %w", name, err)
		}

		if hasFile {
			artifacts = append(artifacts, secretArtifact{
				name: name,
				data: plain,
			})
			fileNode.Value = "./secrets/" + name
			continue
		}

		if envSecrets == nil {
			envSecrets = make(map[string]string)
		}
		envSecrets[envNode.Value] = string(plain)
	}

	return artifacts, envSecrets, nil
}

// isExternalSecret reports whether a secret node declares external: with a truthy value.
func isExternalSecret(sec *yaml.Node) bool {
	ext := mapValue(sec, "external")
	if ext == nil {
		return false
	}
	return ext.Kind != yaml.ScalarNode || ext.Value != "false"
}

// stripAuthoringKeys removes chart authoring keys (meta, values) from the
// rendered document. x-octocompose metadata is kept: it carries no plaintext
// and lets builds and `config show` stay inspectable.
func stripAuthoringKeys(root *yaml.Node) {
	deleteMapKey(root, "meta")
	deleteMapKey(root, "values")
}

func validateComposeSpec(cueCtx *cue.Context, v1Val cue.Value, composeYAML []byte) error {
	file, err := cueyaml.Extract("compose.yaml", composeYAML)
	if err != nil {
		return err
	}

	val := cueCtx.BuildFile(file)
	err = val.Err()
	if err != nil {
		return err
	}

	composeDef := v1Val.LookupPath(cue.MakePath(cue.Def("ComposeSpec")))
	return composeDef.Unify(val).Validate(cue.Concrete(true))
}

// buildOutput is everything one render writes under the target dir.
type buildOutput struct {
	project     string
	composeYAML []byte
	artifacts   []secretArtifact
	overlays    []Overlay
	runs        []phaseRun
	services    *yaml.Node
	cwd         string
	rewrites    map[string]string
}

// writeBuildOutput writes the rendered build: the compose file, the feature
// overlays beside it, the materialized secrets, and one file per non-empty
// lifecycle phase. The project dir is entirely the render's output, so every
// entry from a previous render (including overlays of features that are no
// longer active) is dropped before the new set is written; the phase dir is a
// sibling of it and goes with the target dir's own sweep.
func writeBuildOutput(buildDir string, out buildOutput) (string, []string, error) {
	entries, err := os.ReadDir(buildDir)
	if err != nil {
		return "", nil, fmt.Errorf("listing build dir %s: %w", buildDir, err)
	}
	for _, entry := range entries {
		if entry.Name() == out.project {
			continue
		}
		err = os.RemoveAll(filepath.Join(buildDir, entry.Name()))
		if err != nil {
			return "", nil, fmt.Errorf("cleaning stale build %s: %w", entry.Name(), err)
		}
	}

	projectDir := filepath.Join(buildDir, out.project)
	err = os.MkdirAll(projectDir, 0o750)
	if err != nil {
		return "", nil, fmt.Errorf("creating project build dir %s: %w", projectDir, err)
	}

	// Drop the entries this render regenerates - the compose file, its
	// feature overlays, and the secrets dir - so the overlay of a
	// deactivated feature cannot survive a render. Other files in the
	// project dir are not octoctl's to remove (a repaired build keeps them).
	projEntries, err := os.ReadDir(projectDir)
	if err != nil {
		return "", nil, fmt.Errorf("listing project build dir %s: %w", projectDir, err)
	}
	for _, entry := range projEntries {
		name := entry.Name()
		regenerated := name == "secrets" || name == "compose.yaml" ||
			(strings.HasPrefix(name, "compose.") && strings.HasSuffix(name, ".yaml"))
		if !regenerated {
			continue
		}
		err = os.RemoveAll(filepath.Join(projectDir, name))
		if err != nil {
			return "", nil, fmt.Errorf("cleaning stale build output %s: %w", name, err)
		}
	}

	if len(out.artifacts) > 0 {
		secretsDir := filepath.Join(projectDir, "secrets")
		err = os.MkdirAll(secretsDir, 0o700)
		if err != nil {
			return "", nil, fmt.Errorf("creating secrets build dir: %w", err)
		}
		for _, a := range out.artifacts {
			dest := filepath.Join(secretsDir, a.name)
			err = atomicWriteFile(dest, a.data, 0o600)
			if err != nil {
				return "", nil, fmt.Errorf("writing secret %s: %w", a.name, err)
			}
		}
	}

	composePath := filepath.Join(projectDir, "compose.yaml")
	err = atomicWriteFile(composePath, out.composeYAML, 0o644)
	if err != nil {
		return "", nil, fmt.Errorf("writing %s: %w", composePath, err)
	}

	overlayPaths := make([]string, 0, len(out.overlays))
	for _, o := range out.overlays {
		p := filepath.Join(projectDir, "compose."+o.Feature+".yaml")
		err = atomicWriteFile(p, o.YAML, 0o644)
		if err != nil {
			return "", nil, fmt.Errorf("writing %s: %w", p, err)
		}
		overlayPaths = append(overlayPaths, p)
	}

	err = writePhases(buildDir, out.runs, out.services, out.cwd, out.rewrites)
	if err != nil {
		return "", nil, err
	}

	return composePath, overlayPaths, nil
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()

	_, err = tmp.Write(data)
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}

	err = tmp.Chmod(perm)
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}

	err = tmp.Close()
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	err = os.Rename(tmpPath, path)
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	return nil
}

func encodeYAML(doc *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	err := enc.Encode(doc)
	if err != nil {
		return nil, fmt.Errorf("encoding YAML: %w", err)
	}
	err = enc.Close()
	if err != nil {
		return nil, fmt.Errorf("closing YAML encoder: %w", err)
	}

	return buf.Bytes(), nil
}

func mapValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}

	return nil
}

func setMapScalar(m *yaml.Node, key string, val string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1].Kind = yaml.ScalarNode
			m.Content[i+1].Tag = "!!str"
			m.Content[i+1].Value = val
			return
		}
	}

	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	valNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: val}
	m.Content = append([]*yaml.Node{keyNode, valNode}, m.Content...)
}

func setMapNode(m *yaml.Node, key string, val *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = val
			return
		}
	}

	m.Content = append([]*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, val}, m.Content...)
}

func deleteMapKey(m *yaml.Node, key string) {
	if m == nil || m.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
			return
		}
	}
}

// VetModule loads every CUE package under moduleRoot ("./...") and validates
// each instance, returning the first error with its package path.
func VetModule(moduleRoot string) error {
	insts := load.Instances([]string{"./..."}, &load.Config{Dir: moduleRoot})
	for _, inst := range insts {
		if inst.Err != nil {
			return fmt.Errorf("package %s: %w", inst.ImportPath, inst.Err)
		}
		val := cuecontext.New().BuildInstance(inst)
		err := val.Validate()
		if err != nil {
			return fmt.Errorf("package %s: %w", inst.ImportPath, err)
		}
	}
	if len(insts) == 0 {
		return fmt.Errorf("no CUE packages found under %s", moduleRoot)
	}
	return nil
}
