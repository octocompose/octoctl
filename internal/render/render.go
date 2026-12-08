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
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/load"
	"cuelang.org/go/cue/parser"
	cueyaml "cuelang.org/go/encoding/yaml"
	"filippo.io/age"
	"go.yaml.in/yaml/v3"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/schema"
	"github.com/octocompose/octoctl/internal/secrets"
	"github.com/octocompose/octoctl/internal/trust"
)

// ErrInvalidTarget reports a target string not in "<name>@<operator>" format.
var ErrInvalidTarget = errors.New("invalid target format")

// ErrRemoteChart reports a non-local chart reference that is not pinned locally.
var ErrRemoteChart = errors.New("remote chart reference requires local checkout")

// ErrUnknownExtension reports a chart extension name not found under extensions/.
var ErrUnknownExtension = errors.New("unknown chart extension")

// Options configures a render.Build invocation.
type Options struct {
	Cwd              string
	Target           string
	GlobalConfigPath string
	CacheDir         string
	ChartDir         string
	IdentityOptions  *secrets.IdentityOptions
	DryRun           bool
}

// InitHook describes a service x-octocompose.init hook extracted during render.
type InitHook struct {
	Service   string
	Tool      string
	Args      []string
	Operators []string
	On        string
}

// Result holds the rendered Compose project name, YAML output, output file path, and extracted hooks.
type Result struct {
	Project     string
	ComposeFile string
	YAML        []byte
	ChartRef    string
	Octoctl     config.Octoctl
	InitHooks   []InitHook
}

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

	chartRef, extensions, deployOctoctl, cleanUser, err := extractXTopLevel(cueCtx, v1Val, userVal)
	if err != nil {
		return Result{}, err
	}

	if len(extensions) > 0 && opts.ChartDir == "" && chartRef == "" {
		return Result{}, fmt.Errorf("x-octocompose.extensions requires x-octocompose.chart")
	}

	effectiveOctoctl := config.MergeOctoctl(globalOctoctl, deployOctoctl)

	chartDef := v1Val.LookupPath(cue.MakePath(cue.Def("Chart")))
	unified := chartDef
	if opts.ChartDir != "" {
		chartVal, err := LoadChartDir(cueCtx, opts.ChartDir, operator, extensions)
		if err != nil {
			return Result{}, err
		}
		unified = unified.Unify(chartVal)
	} else if chartRef != "" {
		chartVal, err := loadChart(ctx, cueCtx, cwd, opts.Target, chartRef, extensions, operator, opts.CacheDir, effectiveOctoctl.Repos.Rewrite)
		if err != nil {
			return Result{}, err
		}
		unified = unified.Unify(chartVal)
	}
	unified = unified.Unify(cleanUser)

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

	var materialized []secretArtifact
	if !opts.DryRun {
		materialized, err = resolveAndReadSecrets(root, cwd, opts.Target, effectiveOctoctl.Age.Identities, opts.IdentityOptions)
		if err != nil {
			return Result{}, err
		}
	}

	initHooks := extractInitHooks(root)
	stripOctoMetadata(root)

	outYAML, err := encodeYAML(&doc)
	if err != nil {
		return Result{}, err
	}

	err = validateComposeSpec(cueCtx, v1Val, outYAML)
	if err != nil {
		return Result{}, fmt.Errorf("validating rendered compose.yaml against Compose Spec: %w", err)
	}

	if opts.DryRun {
		return Result{
			Project:   project,
			YAML:      outYAML,
			ChartRef:  chartRef,
			Octoctl:   effectiveOctoctl,
			InitHooks: initHooks,
		}, nil
	}

	composePath, err := writeBuildOutput(cwd, opts.Target, project, outYAML, materialized)
	if err != nil {
		return Result{}, err
	}

	return Result{
		Project:     project,
		ComposeFile: composePath,
		YAML:        outYAML,
		ChartRef:    chartRef,
		Octoctl:     effectiveOctoctl,
		InitHooks:   initHooks,
	}, nil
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

func extractXTopLevel(cueCtx *cue.Context, v1Val cue.Value, userVal cue.Value) (string, []string, config.Octoctl, cue.Value, error) {
	var chartRef string
	var extensions []string
	var deployOctoctl config.Octoctl
	var valuesVal cue.Value

	xOcto := userVal.LookupPath(cue.MakePath(cue.Str("x-octocompose")))
	if xOcto.Exists() {
		xTopDef := v1Val.LookupPath(cue.MakePath(cue.Def("XTopLevel")))
		err := xTopDef.Unify(xOcto).Validate(cue.Concrete(true))
		if err != nil {
			return "", nil, config.Octoctl{}, cue.Value{}, fmt.Errorf("validating x-octocompose: %w", err)
		}

		chartVal := xOcto.LookupPath(cue.MakePath(cue.Str("chart")))
		if chartVal.Exists() {
			chartRef, err = chartVal.String()
			if err != nil {
				return "", nil, config.Octoctl{}, cue.Value{}, fmt.Errorf("reading x-octocompose.chart: %w", err)
			}
		}

		extVal := xOcto.LookupPath(cue.MakePath(cue.Str("extensions")))
		if extVal.Exists() {
			iter, err := extVal.List()
			if err != nil {
				return "", nil, config.Octoctl{}, cue.Value{}, fmt.Errorf("reading x-octocompose.extensions: %w", err)
			}
			for iter.Next() {
				s, err := iter.Value().String()
				if err != nil {
					return "", nil, config.Octoctl{}, cue.Value{}, fmt.Errorf("reading x-octocompose.extensions entry: %w", err)
				}
				extensions = append(extensions, s)
			}
		}

		octoctlVal := xOcto.LookupPath(cue.MakePath(cue.Str("octoctl")))
		if octoctlVal.Exists() {
			encoded, err := cueyaml.Encode(octoctlVal)
			if err != nil {
				return "", nil, config.Octoctl{}, cue.Value{}, fmt.Errorf("encoding x-octocompose.octoctl: %w", err)
			}
			err = yaml.Unmarshal(encoded, &deployOctoctl)
			if err != nil {
				return "", nil, config.Octoctl{}, cue.Value{}, fmt.Errorf("parsing x-octocompose.octoctl: %w", err)
			}
		}

		v := xOcto.LookupPath(cue.MakePath(cue.Str("values")))
		if v.Exists() {
			valuesVal = v
		}
	}

	clean := cueCtx.CompileString("{}")
	iter, err := userVal.Fields(cue.Optional(true))
	if err != nil {
		return "", nil, config.Octoctl{}, cue.Value{}, fmt.Errorf("inspecting compose fields: %w", err)
	}

	for iter.Next() {
		sel := iter.Selector()
		if sel.Unquoted() == "x-octocompose" {
			continue
		}
		clean = clean.FillPath(cue.MakePath(sel), iter.Value())
	}

	if chartRef != "" && valuesVal.Exists() {
		clean = clean.FillPath(cue.MakePath(cue.Str("values")), valuesVal)
	}

	return chartRef, extensions, deployOctoctl, clean, nil
}

func loadChart(
	ctx context.Context,
	cueCtx *cue.Context,
	cwd string,
	target string,
	chartRef string,
	extensions []string,
	operator string,
	cacheDir string,
	repoRewrites map[string]string,
) (cue.Value, error) {
	isLocal := chartRef == "." || chartRef == ".." ||
		strings.HasPrefix(chartRef, "./") || strings.HasPrefix(chartRef, "../") ||
		filepath.IsAbs(chartRef)
	if isLocal {
		chartDir := chartRef
		if !filepath.IsAbs(chartDir) {
			chartDir = filepath.Join(cwd, chartRef)
		}
		return LoadChartDir(cueCtx, filepath.Clean(chartDir), operator, extensions)
	}

	ref, err := git.ParseRef(chartRef)
	if err != nil {
		return cue.Value{}, fmt.Errorf("%w: %w", ErrRemoteChart, err)
	}

	pin, err := git.ReadSourcePin(cwd, ref.Repo)
	if err != nil {
		if errors.Is(err, git.ErrNotFound) {
			return cue.Value{}, fmt.Errorf("%w: %s (not pinned under octocompose/sources/)", ErrRemoteChart, chartRef)
		}
		return cue.Value{}, err
	}

	ver := ref.Version
	if ver.Semver == "" || ver.Revision < 1 {
		ver, err = git.ReadTargetVersion(cwd, target, ref.Repo, ref.Subpath)
		if err != nil {
			if errors.Is(err, git.ErrNotFound) {
				return cue.Value{}, fmt.Errorf("%w: %s (no pinned version for target %s)", ErrRemoteChart, chartRef, target)
			}
			return cue.Value{}, err
		}
	}

	if cacheDir == "" {
		cacheDir, err = git.DefaultCacheDir()
		if err != nil {
			return cue.Value{}, err
		}
	}

	repoDir := git.RepoCacheDir(cacheDir, ref.Repo)
	if !git.HasCommit(ctx, repoDir, pin.Revision) {
		cloneURL := pin.URL
		if rewritten := config.RewriteRepo(ref.Repo, repoRewrites); rewritten != ref.Repo {
			cloneURL = git.ResolveCloneURL(ref.Repo, repoRewrites)
		}
		repoDir, _, _, err = git.Sync(ctx, cacheDir, ref.Repo, cloneURL, pin.Branch)
		if err != nil {
			return cue.Value{}, err
		}
	}

	signers, err := trust.LoadSigners(trust.SignersDir(cwd, ref.Repo))
	if err != nil {
		return cue.Value{}, err
	}
	_, err = trust.VerifyCommit(ctx, repoDir, pin.Revision, signers)
	if err != nil {
		return cue.Value{}, fmt.Errorf("verifying pinned chart repo %s: %w", ref.Repo, err)
	}

	chartRel := ver.String()
	if ref.Subpath != "" {
		chartRel = ref.Subpath + "/" + ver.String()
	}

	err = git.Checkout(ctx, repoDir, pin.Revision, chartRel)
	if err != nil {
		return cue.Value{}, err
	}

	return LoadChartDir(cueCtx, filepath.Join(repoDir, filepath.FromSlash(chartRel)), operator, extensions)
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

// LoadChartDir loads a chart directory and any enabled extensions in a single CUE instance.
func LoadChartDir(cueCtx *cue.Context, chartDir string, operator string, extensions []string) (cue.Value, error) {
	var loadArgs []string
	var tagFiles []string

	if len(extensions) == 0 {
		baseFiles, err := dirCUEFiles(chartDir)
		if err != nil {
			return cue.Value{}, fmt.Errorf("loading chart %s: %w", chartDir, err)
		}
		loadArgs = []string{"."}
		tagFiles = baseFiles
	} else {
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
				loadArgs = append(loadArgs, rel)
				tagFiles = append(tagFiles, abs)
			}
			return nil
		}

		err = addDir("")
		if err != nil {
			return cue.Value{}, fmt.Errorf("loading chart %s: %w", chartDir, err)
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
	err := val.Err()
	if err != nil {
		return cue.Value{}, fmt.Errorf("building chart %s: %w", chartDir, err)
	}

	return val, nil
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
			if (isBind && !filepath.IsAbs(srcNode.Value)) || isRelativeHostPath(srcNode.Value) {
				srcNode.Value = filepath.Join(cwd, srcNode.Value)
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
		node.Value = resolveRelativePath(cwd, node.Value)
	case yaml.MappingNode:
		ctxNode := mapValue(node, "context")
		if ctxNode != nil && ctxNode.Kind == yaml.ScalarNode {
			ctxNode.Value = resolveRelativePath(cwd, ctxNode.Value)
		}
	default:
	}
}

func isRelativeHostPath(p string) bool {
	return p == "." || p == ".." || strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../")
}

func resolveRelativePath(cwd string, p string) string {
	if p == "" || filepath.IsAbs(p) || strings.Contains(p, "://") {
		return p
	}

	return filepath.Join(cwd, p)
}

func resolveAndReadSecrets(
	root *yaml.Node,
	cwd string,
	target string,
	configIdentityFiles []string,
	identityOverride *secrets.IdentityOptions,
) ([]secretArtifact, error) {
	secretsNode := mapValue(root, "secrets")
	if secretsNode == nil || secretsNode.Kind != yaml.MappingNode {
		return nil, nil
	}

	var identities []age.Identity
	identitiesLoaded := false
	var artifacts []secretArtifact

	for i := 0; i+1 < len(secretsNode.Content); i += 2 {
		name := secretsNode.Content[i].Value
		sec := secretsNode.Content[i+1]
		if sec.Kind != yaml.MappingNode {
			continue
		}

		fileNode := mapValue(sec, "file")
		if fileNode == nil || fileNode.Kind != yaml.ScalarNode || fileNode.Value == "" {
			continue
		}

		resolved, err := secrets.Resolve(cwd, target, fileNode.Value)
		if err != nil {
			return nil, fmt.Errorf("resolving secret %s: %w", name, err)
		}

		if resolved.Encrypted && !identitiesLoaded {
			idOpts := secrets.DefaultIdentityOptions(configIdentityFiles)
			if identityOverride != nil {
				idOpts = *identityOverride
			}
			identities, err = secrets.LoadIdentities(idOpts)
			if err != nil {
				return nil, fmt.Errorf("loading age identities: %w", err)
			}
			identitiesLoaded = true
		}

		plain, err := secrets.ReadSecret(resolved, identities)
		if err != nil {
			return nil, fmt.Errorf("reading secret %s: %w", name, err)
		}

		artifacts = append(artifacts, secretArtifact{
			name: name,
			data: plain,
		})
		fileNode.Value = "./secrets/" + name
	}

	return artifacts, nil
}

func extractInitHooks(root *yaml.Node) []InitHook {
	services := mapValue(root, "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return nil
	}

	var hooks []InitHook
	for i := 0; i+1 < len(services.Content); i += 2 {
		svcName := services.Content[i].Value
		svc := services.Content[i+1]
		xOcto := mapValue(svc, "x-octocompose")
		initList := mapValue(xOcto, "init")
		if initList == nil || initList.Kind != yaml.SequenceNode {
			continue
		}

		for _, item := range initList.Content {
			if item.Kind != yaml.MappingNode {
				continue
			}
			var raw struct {
				Tool      string   `yaml:"tool"`
				Args      []string `yaml:"args"`
				Operators []string `yaml:"operators"`
				On        string   `yaml:"on"`
			}
			err := item.Decode(&raw)
			if err != nil || raw.Tool == "" {
				continue
			}
			if raw.On == "" {
				raw.On = "always"
			}
			hooks = append(hooks, InitHook{
				Service:   svcName,
				Tool:      raw.Tool,
				Args:      raw.Args,
				Operators: raw.Operators,
				On:        raw.On,
			})
		}
	}

	return hooks
}

func stripOctoMetadata(root *yaml.Node) {
	deleteMapKey(root, "meta")
	deleteMapKey(root, "values")
	deleteMapKey(root, "x-octocompose")

	for _, section := range []string{"services", "secrets"} {
		m := mapValue(root, section)
		if m == nil || m.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i+1].Kind == yaml.MappingNode {
				deleteMapKey(m.Content[i+1], "x-octocompose")
			}
		}
	}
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

func writeBuildOutput(
	cwd string,
	target string,
	project string,
	composeYAML []byte,
	artifacts []secretArtifact,
) (string, error) {
	targetDir := filepath.Join(cwd, "builds", target)
	err := os.MkdirAll(targetDir, 0o750)
	if err != nil {
		return "", fmt.Errorf("creating build dir %s: %w", targetDir, err)
	}

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return "", fmt.Errorf("listing build dir %s: %w", targetDir, err)
	}
	for _, entry := range entries {
		if entry.Name() == project {
			continue
		}
		err = os.RemoveAll(filepath.Join(targetDir, entry.Name()))
		if err != nil {
			return "", fmt.Errorf("cleaning stale build %s: %w", entry.Name(), err)
		}
	}

	projectDir := filepath.Join(targetDir, project)
	err = os.MkdirAll(projectDir, 0o750)
	if err != nil {
		return "", fmt.Errorf("creating project build dir %s: %w", projectDir, err)
	}

	secretsDir := filepath.Join(projectDir, "secrets")
	err = os.RemoveAll(secretsDir)
	if err != nil {
		return "", fmt.Errorf("cleaning secrets build dir: %w", err)
	}
	if len(artifacts) > 0 {
		err = os.MkdirAll(secretsDir, 0o700)
		if err != nil {
			return "", fmt.Errorf("creating secrets build dir: %w", err)
		}
		for _, a := range artifacts {
			dest := filepath.Join(secretsDir, a.name)
			err = atomicWriteFile(dest, a.data, 0o600)
			if err != nil {
				return "", fmt.Errorf("writing secret %s: %w", a.name, err)
			}
		}
	}

	composePath := filepath.Join(projectDir, "compose.yaml")
	err = atomicWriteFile(composePath, composeYAML, 0o644)
	if err != nil {
		return "", fmt.Errorf("writing %s: %w", composePath, err)
	}

	return composePath, nil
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
