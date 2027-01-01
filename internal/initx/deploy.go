package initx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"go.yaml.in/yaml/v3"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/operator"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/secrets"
	"github.com/octocompose/octoctl/internal/shared"
)

// DeployOptions carries what `octo init <chart-ref> [dir]` reads.
type DeployOptions struct {
	ChartArg   string
	DestDir    string
	TargetName string
	ExplicitOp string
	Format     string
	Ext        []string
	Values     string
	CacheDir   string
	Yes        bool
	Force      bool
	DryRun     bool
}

// TargetOptions carries what `octo init` (no args) reads.
type TargetOptions struct {
	TargetName string
	ExplicitOp string
	Yes        bool
	Force      bool
	DryRun     bool
}

// UserDeployment initializes a deployment from a chart ref in destDir, or adds
// the chart to an existing deployment found there.
func UserDeployment(ctx context.Context, eng *octo.Engine, opts DeployOptions) error {
	chartArg := opts.ChartArg
	destDir := opts.DestDir
	targetName, explicitOp := opts.TargetName, opts.ExplicitOp

	force := opts.Force
	dryRun := opts.DryRun

	// A destination that already has a compose file is an existing deployment:
	// adding a chart instead of refusing (or wiping with --force).
	if !force {
		_, discErr := config.Discover(destDir, "")
		if discErr == nil {
			return addChartToDeployment(ctx, eng, opts)
		} else if !errors.Is(discErr, config.ErrNotFound) {
			return discErr
		}
	}

	// A fresh deployment becomes a signed git repository; refuse before
	// creating anything when the git identity cannot sign.
	if !dryRun {
		signingKey, err := octogit.ConfigValue("", "user.signingkey")
		if err != nil {
			return err
		}
		if signingKey == "" {
			return fmt.Errorf("git user.signingkey is not configured; the deployment repository is signed from its genesis commit on, set a key: git config --global user.signingkey <path-to-private-key>")
		}
		userName, err := octogit.ConfigValue("", "user.name")
		if err != nil {
			return err
		}
		userEmail, err := octogit.ConfigValue("", "user.email")
		if err != nil {
			return err
		}
		if userName == "" || userEmail == "" {
			return fmt.Errorf("git user.name and user.email are required for the deployment genesis commit: git config --global user.name <name> && git config --global user.email <email>")
		}
	}

	var chartDir string
	var chartRefForConfig string
	var pin *gitChartPin

	// Validate local chart paths before creating destDir or prompting, so a
	// missing or unloadable chart fails immediately with zero prompts.
	if isLocalChartRef(chartArg) {
		resolved, resErr := resolveLocalChartDir(eng.Cwd, chartArg)
		if resErr != nil {
			return resErr
		}
		_, loadErr := render.LoadChartDir(cuecontext.New(), resolved, "", nil, eng.RuntimeExtensions)
		if loadErr != nil {
			return loadErr
		}
		chartDir = resolved
		chartRefForConfig = localChartRefForConfig(destDir, chartArg, chartDir)
	}

	// Refuse a bad destination now, but replace it only once the new deployment
	// is complete: everything is built in a scratch dir and moved in at the end.
	checkOut := io.Discard
	scratchParent := filepath.Dir(destDir)
	if dryRun {
		checkOut = eng.Out
		scratchParent = ""
	}
	err := shared.PrepareInitDir(checkOut, eng.Cwd, destDir, force, true)
	if err != nil {
		return err
	}
	if !dryRun {
		err = os.MkdirAll(scratchParent, 0o750)
		if err != nil {
			return fmt.Errorf("creating %s: %w", scratchParent, err)
		}
	}
	workDir, err := os.MkdirTemp(scratchParent, ".octoctl-init-*")
	if err != nil {
		return fmt.Errorf("creating scratch dir: %w", err)
	}
	defer func() {
		_ = os.RemoveAll(workDir)
		_ = os.Remove(workDir + ".lock")
	}()

	globalCfg, err := config.LoadGlobal(eng.GlobalConfigPath)
	if err != nil {
		return err
	}

	if !isLocalChartRef(chartArg) {
		p, fetchErr := fetchGitChartSource(ctx, eng, opts.CacheDir, opts.Yes, chartArg, globalCfg, "")
		if fetchErr != nil {
			return fetchErr
		}
		_, loadErr := render.LoadChartDir(cuecontext.New(), p.chartDir, "", nil, eng.RuntimeExtensions)
		if loadErr != nil {
			return loadErr
		}
		pin = &p
		chartDir = p.chartDir
		chartRefForConfig = p.refForCfg
	}

	// Format, project name, target, and operator selection.
	formatChoice := strings.ToLower(strings.TrimSpace(opts.Format))
	if formatChoice == "" {
		formatChoice, err = eng.PromptLine("Config format (yaml/cue)", "yaml")
		if err != nil {
			return err
		}
		formatChoice = strings.ToLower(strings.TrimSpace(formatChoice))
	}
	if formatChoice != "yaml" && formatChoice != "cue" {
		return fmt.Errorf("unsupported config format %q (expected yaml or cue)", formatChoice)
	}

	projectName, err := eng.PromptLine("Project name", filepath.Base(destDir))
	if err != nil {
		return err
	}

	destEng := eng.Clone(workDir, nil)

	op, target, err := resolveInitOperator(ctx, eng, destEng, globalCfg, targetName, explicitOp)
	if err != nil {
		return err
	}

	if !opts.Yes {
		err = op.Init(ctx, target)
		if err != nil {
			return err
		}
	}

	var backupMode string
	_, hasBackup := op.(octo.Backup)
	if hasBackup {
		backupMode = "auto"
		if !opts.Yes {
			backupChoice, promptErr := eng.PromptLine("Automatic backups before upgrades (auto/off)", "auto")
			if promptErr != nil {
				return promptErr
			}
			backupChoice = strings.ToLower(strings.TrimSpace(backupChoice))
			if backupChoice != "auto" && backupChoice != "off" {
				return fmt.Errorf("unsupported backup mode %q (expected auto or off)", backupChoice)
			}
			backupMode = backupChoice
		}
	}

	err = os.MkdirAll(destEng.TargetDir(target), 0o750) //nolint:gosec // user-supplied target name
	if err != nil {
		return fmt.Errorf("creating target dir %s: %w", destEng.TargetDir(target), err)
	}

	if pin != nil {
		err = shared.WriteSourcePin(workDir, pin.repo, pin.source)
		if err != nil {
			return err
		}
		err = shared.WriteTargetVersion(workDir, target, pin.repo, pin.subpath, pin.version)
		if err != nil {
			return err
		}
	}

	selectedExts, valueLines, chartVal, err := selectChart(ctx, eng, opts, chartDir, op.Name(), projectName, formatChoice)
	if err != nil {
		return err
	}

	// Feature values: prompt every feature active on this target's
	// operator+context and shipped by the chart's repo.
	features, err := promptFeatureValues(ctx, eng, op, target, globalCfg, chartDir, chartVal, valueLines, formatChoice)
	if err != nil {
		return err
	}

	filled, err := checkFilledChart(eng, chartVal, valueLines, formatChoice, op.Name())
	if err != nil {
		return err
	}

	destRoot, err := os.OpenRoot(workDir)
	if err != nil {
		return fmt.Errorf("opening deployment dir %s: %w", workDir, err)
	}
	defer func() { _ = destRoot.Close() }()

	if formatChoice == "yaml" {
		err = writeInitComposeYAML(destRoot, chartArg, projectName, chartRefForConfig, selectedExts, valueLines, backupMode, features)
	} else {
		err = writeInitComposeCUE(destRoot, chartArg, projectName, chartRefForConfig, selectedExts, valueLines, backupMode, features)
	}
	if err != nil {
		return err
	}

	_, err = initChartSecrets(eng, workDir, target, filled, globalCfg.Age.Recipients, opts.Yes, dryRun)
	if err != nil {
		return err
	}

	err = destRoot.WriteFile(".gitignore", []byte(shared.DefaultGitignore), 0o600)
	if err != nil {
		return fmt.Errorf("writing .gitignore: %w", err)
	}

	if dryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run: would initialize deployment in %s (target: %s)\n", destDir, target)
		return err
	}

	// The deployment is a git repository from day 0: its initial state is the
	// signed genesis commit of the deployment's own trust chain.
	err = octogit.Init(workDir)
	if err != nil {
		return err
	}
	err = populateGitSigner(workDir)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(workDir)
	if err != nil {
		return fmt.Errorf("reading %s: %w", workDir, err)
	}
	for _, entry := range entries {
		if entry.Name() == ".git" {
			continue
		}
		// By name: the user's own git excludes must not drop a generated file.
		err = octogit.Stage(ctx, workDir, entry.Name())
		if err != nil {
			return err
		}
	}
	sha, err := octogit.CommitSigned(ctx, workDir, "Initial deployment")
	if err != nil {
		return fmt.Errorf("committing deployment genesis: %w", err)
	}
	_, err = octogit.Verify(ctx, octogit.Config{Dir: workDir}, "", sha)
	if err != nil {
		return fmt.Errorf("verifying deployment genesis commit: %w", err)
	}

	err = shared.PrepareInitDir(eng.Out, eng.Cwd, destDir, force, false)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		err = os.Rename(filepath.Join(workDir, entry.Name()), filepath.Join(destDir, entry.Name()))
		if err != nil {
			return fmt.Errorf("moving the deployment into %s: %w", destDir, err)
		}
	}

	_, err = fmt.Fprintf(eng.Out, "initialized deployment in %s (target: %s)\n", destDir, target)
	return err
}

// selectChart resolves one chart's extensions and values from the flags or by
// prompting. The returned chart has the extensions but not the values.
func selectChart(ctx context.Context, eng *octo.Engine, opts DeployOptions, chartDir string, opName string, projectName string, format string) ([]string, []string, cue.Value, error) {
	cueCtx := cuecontext.New()
	discoveredExts, err := render.DiscoverExtensions(chartDir)
	if err != nil {
		return nil, nil, cue.Value{}, err
	}

	extFlag := opts.Ext
	var selectedExts []string
	var chartVal cue.Value

	if len(discoveredExts) > 0 || len(extFlag) > 0 {
		if len(discoveredExts) == 0 {
			return nil, nil, cue.Value{}, fmt.Errorf("chart %s defines no extensions", opts.ChartArg)
		}

		if len(extFlag) > 0 {
			selectedExts, err = parseExtensionSelection(extFlag, discoveredExts)
			if err != nil {
				return nil, nil, cue.Value{}, err
			}
			chartVal, err = render.LoadChartDir(cueCtx, chartDir, opName, selectedExts, eng.RuntimeExtensions)
			if err != nil {
				return nil, nil, cue.Value{}, err
			}
		} else {
			baseVal, loadErr := render.LoadChartDir(cueCtx, chartDir, opName, nil, eng.RuntimeExtensions)
			if loadErr != nil {
				return nil, nil, cue.Value{}, loadErr
			}

			selectedExts, err = selectInitExtensions(eng, baseVal, discoveredExts, opts.Yes)
			if err != nil {
				return nil, nil, cue.Value{}, err
			}

			if len(selectedExts) > 0 {
				chartVal, err = render.LoadChartDir(cueCtx, chartDir, opName, selectedExts, eng.RuntimeExtensions)
				if err != nil {
					return nil, nil, cue.Value{}, err
				}
			} else {
				chartVal = baseVal
			}
		}
	} else {
		chartVal, err = render.LoadChartDir(cueCtx, chartDir, opName, nil, eng.RuntimeExtensions)
		if err != nil {
			return nil, nil, cue.Value{}, err
		}
	}

	var valueLines []string
	valuesFlag := opts.Values
	if valuesFlag != "" {
		valueLines, err = loadValuesFile(eng, valuesFlag, format)
		if err != nil {
			return nil, nil, cue.Value{}, err
		}
		// Validate before writing: render the values against the chart once, so
		// a bad values file fails here with the chart's own error.
		err = render.ValidateValuesExample(ctx, chartDir, render.ChartExample{
			Name: projectName,
			Kind: render.ExampleValues,
			Path: shared.ResolvePath(eng.Cwd, valuesFlag),
		})
		if err != nil {
			return nil, nil, cue.Value{}, fmt.Errorf("invalid values file %s: %w", valuesFlag, err)
		}
	} else {
		valuesVal := chartVal.LookupPath(cue.ParsePath("values"))
		if valuesVal.Exists() {
			// Pattern-constrained values fields are keyed by rendered
			// service name, so proposing services needs the chart filled
			// with the answers collected so far.
			propose := func() ([]string, error) {
				inst, err := filledChartInstance(chartVal, valueLines, format)
				if err != nil {
					return nil, err
				}
				return proposedServices(inst)
			}
			err = collectValuePrompts(eng, valuesVal, nil, 2, format, &valueLines, false, map[string]string{}, propose)
			if err != nil {
				return nil, nil, cue.Value{}, err
			}
		}
	}

	return selectedExts, valueLines, chartVal, nil
}

// checkFilledChart fills the chart with its values and prints its messages,
// failing on the ones that refuse the deployment.
func checkFilledChart(eng *octo.Engine, chartVal cue.Value, valueLines []string, format string, opName string) (cue.Value, error) {
	filled, err := filledChartInstance(chartVal, valueLines, format)
	if err != nil {
		return cue.Value{}, err
	}
	errs, warnings, deprecations, info, refuses := render.CollectMessages(filled)
	reason, ok := refuses[opName]
	if ok {
		return cue.Value{}, fmt.Errorf("%w: chart refuses %s: %s", render.ErrDiagnostics, opName, reason)
	}
	if len(errs) > 0 {
		return cue.Value{}, fmt.Errorf("%w: %s", render.ErrDiagnostics, strings.Join(errs, "; "))
	}

	return filled, render.PrintMessages(eng.Out, errs, warnings, deprecations, info)
}

// Target adds one octocompose/targets/<name>@<op>/ target to the deployment
// in eng.Cwd. It never touches the compose file, secrets/, signers, recipients,
// sources, or other targets; chart version pins are copied, not verified - that
// stays with up/upgrade.
func Target(ctx context.Context, eng *octo.Engine, opts TargetOptions) (retErr error) {
	_, err := config.Discover(eng.Cwd, "")
	if err != nil {
		if errors.Is(err, config.ErrNotFound) {
			return fmt.Errorf("no deployment in %s (pass <chart-ref> [dir] to create one): %w", eng.Cwd, err)
		}
		return err
	}

	name, opArg := opts.TargetName, opts.ExplicitOp

	dryRun := opts.DryRun
	if !dryRun {
		err = shared.VerifyDeployment(ctx, eng.Cwd)
		if err != nil {
			return err
		}
	}
	workDir := eng.Cwd
	if dryRun {
		scratch, tmpErr := os.MkdirTemp("", "octoctl-init-dryrun-*")
		if tmpErr != nil {
			return fmt.Errorf("creating dry-run scratch dir: %w", tmpErr)
		}
		defer func() { _ = os.RemoveAll(scratch) }()
		workDir = scratch
	}

	destEng := eng.Clone(workDir, nil)

	globalCfg, err := config.LoadGlobal(eng.GlobalConfigPath)
	if err != nil {
		return err
	}

	targetsDir := filepath.Join(eng.Cwd, shared.DeploymentDir, shared.TargetsDir)
	entries, readErr := os.ReadDir(targetsDir)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Errorf("reading targets dir %s: %w", targetsDir, readErr)
	}
	var sameName []string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), name+"@") {
			sameName = append(sameName, entry.Name())
		}
	}

	opChoice := opArg
	if opChoice == "" {
		defaultOp := globalCfg.Operator
		if defaultOp == "" {
			for _, candidate := range operator.All(destEng) {
				if !candidate.Available(ctx) {
					continue
				}
				if slices.Contains(sameName, name+"@"+candidate.Name()) {
					continue
				}
				defaultOp = candidate.Name()
				break
			}
		}
		opChoice, err = eng.PromptLine("Operator (incus/podman/docker)", defaultOp)
		if err != nil {
			return err
		}
	}

	op, err := operator.NewOperator(opChoice, destEng)
	if err != nil {
		return err
	}
	target := name + "@" + op.Name()

	targetDir := filepath.Join(targetsDir, target)
	_, statErr := os.Stat(targetDir) //nolint:gosec // user-supplied target name
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("checking target dir %s: %w", targetDir, statErr)
	}
	if statErr == nil {
		if !opts.Force {
			return fmt.Errorf("target %s already exists (use --force to reinitialize)", target)
		}
		if dryRun {
			_, err = fmt.Fprintf(eng.Out, "dry-run: would delete %s\n", targetDir)
			if err != nil {
				return err
			}
		} else {
			// Outside targets/, so nothing lists it as a target meanwhile.
			replaced := filepath.Join(eng.Cwd, shared.DeploymentDir, ".replaced-"+target)
			err = os.Rename(targetDir, replaced) //nolint:gosec // user-supplied target name
			if err != nil {
				return fmt.Errorf("moving target dir %s aside: %w", targetDir, err)
			}
			defer func() {
				if retErr == nil {
					retErr = os.RemoveAll(replaced)
					return
				}
				retErr = errors.Join(retErr, os.RemoveAll(targetDir), os.Rename(replaced, targetDir))
			}()
		}
	}

	if !opts.Yes {
		err = op.Init(ctx, target)
		if err != nil {
			return err
		}
	}

	err = os.MkdirAll(destEng.TargetDir(target), 0o750) //nolint:gosec // user-supplied target name
	if err != nil {
		return fmt.Errorf("creating target dir %s: %w", destEng.TargetDir(target), err)
	}

	pins, err := shared.ListSourcePins(eng.Cwd)
	if err != nil {
		return err
	}
	for repo := range pins {
		versions, listErr := shared.ListTargetVersions(eng.Cwd, repo)
		if listErr != nil {
			return listErr
		}
		subpaths := make(map[string]bool)
		for _, tv := range versions {
			subpaths[tv.Subpath] = true
		}
		for subpath := range subpaths {
			ver, ok := highestTargetVersion(versions, subpath, name)
			if !ok {
				ver, ok = highestTargetVersion(versions, subpath, "")
			}
			if !ok {
				continue
			}
			err = shared.WriteTargetVersion(workDir, target, repo, subpath, ver)
			if err != nil {
				return err
			}
		}
	}

	if dryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run: would initialize target %s in %s\n", target, eng.Cwd)
	} else {
		_, err = shared.CommitDeployment(ctx, workDir, "init: add target "+target, path.Join(shared.DeploymentDir, shared.TargetsDir, target))
		if err == nil {
			_, err = fmt.Fprintf(eng.Out, "initialized target %s in %s\n", target, eng.Cwd)
		}
	}
	if err != nil {
		return err
	}

	others := 0
	for _, existing := range sameName {
		if existing != target {
			others++
		}
	}
	if others > 0 {
		_, err = fmt.Fprintf(eng.Out, "note: multiple %s@* targets; select one with -o <op>, -t %s@<op>, or OCTOCOMPOSE_OPERATOR\n", name, name)
	} else {
		_, err = fmt.Fprintf(eng.Out, "note: first %s@* target; plain octoctl up now selects it\n", name)
	}
	return err
}

// highestTargetVersion returns the highest pinned version for subpath among the
// targets whose name matches name, or among all targets when name is empty.
func highestTargetVersion(versions []shared.TargetVersion, subpath string, name string) (shared.Version, bool) {
	var best shared.Version
	found := false
	for _, tv := range versions {
		if tv.Subpath != subpath {
			continue
		}
		if name != "" && !strings.HasPrefix(tv.Target, name+"@") {
			continue
		}
		if !found || shared.CompareVersion(tv.Version, best) > 0 {
			best = tv.Version
			found = true
		}
	}

	return best, found
}

// gitChartPin carries everything needed to pin and load one Git chart ref.
type gitChartPin struct {
	repo      string
	subpath   string
	source    shared.SourcePin
	version   shared.Version
	chartDir  string
	refForCfg string
}

// isLocalChartRef reports whether a chart argument is a local path rather than a Git ref.
func isLocalChartRef(chartArg string) bool {
	return chartArg == "." || chartArg == ".." ||
		strings.HasPrefix(chartArg, "./") || strings.HasPrefix(chartArg, "../") ||
		filepath.IsAbs(chartArg)
}

// resolveLocalChartDir resolves a local chart path to a concrete directory
// containing .cue files. If the path points at a chart's version parent
// (e.g. apps/immich or apps/immich/v1.0.0), it picks the latest <semver>/r<N>.
func resolveLocalChartDir(cwd string, chartArg string) (string, error) {
	dir := shared.ResolvePath(cwd, chartArg)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("reading chart directory %s: %w", dir, err)
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".cue") {
			return dir, nil
		}
	}

	versions, err := shared.DiscoverVersions(dir)
	if err != nil {
		return "", err
	}
	if len(versions) > 0 {
		latest := versions[len(versions)-1]
		return filepath.Join(dir, latest.Semver, fmt.Sprintf("r%d", latest.Revision)), nil
	}

	// Also accept a <semver> dir containing r<N> revisions directly.
	parentVersions, err := shared.DiscoverVersions(filepath.Dir(dir))
	if err == nil {
		latest, ok := shared.LatestRevision(parentVersions, filepath.Base(dir))
		if ok {
			return filepath.Join(dir, fmt.Sprintf("r%d", latest.Revision)), nil
		}
	}

	return "", fmt.Errorf("loading chart %s: no .cue files or <semver>/r<N> versions found", dir)
}

// localChartRefForConfig renders a local chart path as written into compose.yaml.
func localChartRefForConfig(destDir string, chartArg string, chartDir string) string {
	if filepath.IsAbs(chartArg) {
		return chartDir
	}
	rel, relErr := filepath.Rel(destDir, chartDir)
	if relErr != nil {
		return chartDir
	}
	rel = filepath.ToSlash(rel)
	if rel != "." && rel != ".." && !strings.HasPrefix(rel, "./") && !strings.HasPrefix(rel, "../") {
		rel = "./" + rel
	}
	return rel
}

// fetchGitChartSource syncs and verifies a Git chart ref, records its pin,
// and resolves the version to pin.
func fetchGitChartSource(ctx context.Context, eng *octo.Engine, cacheDir string, assumeYes bool, chartArg string, globalCfg config.Octoctl, deployDir string) (gitChartPin, error) {
	ref, err := shared.ResolveRef(ctx, chartArg, globalCfg.Repos.Rewrite)
	if err != nil {
		return gitChartPin{}, err
	}

	if cacheDir == "" {
		envCacheDir, _ := os.LookupEnv("OCTOCOMPOSE_CACHE_DIR")
		cacheDir = strings.TrimSpace(envCacheDir)
	}
	if cacheDir == "" {
		cacheDir, err = octogit.DefaultCacheDir()
		if err != nil {
			return gitChartPin{}, err
		}
	}

	cloneURL := shared.ResolveCloneURL(ref.Repo, globalCfg.Repos.Rewrite)
	repoDir, branch, headRev, err := octogit.Sync(ctx, cacheDir, ref.Repo, cloneURL, ref.Branch)
	if err != nil {
		return gitChartPin{}, err
	}

	modPrefix, err := shared.DetectModuleRoot(ctx, repoDir, headRev)
	if err != nil {
		return gitChartPin{}, fmt.Errorf("detecting module root in %s: %w", ref.Repo, err)
	}

	var pinned shared.SourcePin
	if deployDir != "" {
		pinned, err = shared.ReadSourcePin(deployDir, ref.Repo)
		if err != nil && !errors.Is(err, shared.ErrNotFound) {
			return gitChartPin{}, err
		}
	}
	isPinned := pinned.Revision != ""
	if isPinned && pinned.Branch != branch {
		return gitChartPin{}, fmt.Errorf("deployment pins %s at branch %s, refusing to re-pin to %s: one branch per repo per deployment", ref.Repo, pinned.Branch, branch)
	}

	cfg := octogit.Config{Dir: repoDir, Prefix: modPrefix, Pin: pinned.SignersHash}
	res, err := octogit.Verify(ctx, cfg, pinned.Revision, headRev)
	if err != nil {
		return gitChartPin{}, fmt.Errorf("verifying chart repo trust chain: %w", err)
	}

	_, _ = fmt.Fprintf(eng.Out, "Commit %s signed by %s/%s %s\n", shared.ShortRev(headRev), res.Commit.Role, res.Commit.UUID, res.Commit.Fingerprint)
	if !assumeYes && !isPinned {
		ans, promptErr := eng.PromptLine(fmt.Sprintf("Trust signers from %s/signing/? (y/N)", ref.Repo), "N")
		if promptErr != nil {
			return gitChartPin{}, promptErr
		}
		if !strings.EqualFold(ans, "y") && !strings.EqualFold(ans, "yes") {
			return gitChartPin{}, fmt.Errorf("aborted: chart signers not trusted")
		}
	}

	// A bare ref (empty subpath) resolves into the vendor namespace octo/.
	subpath := ref.Subpath
	if subpath == "" {
		subpath = shared.ModuleRootPrefix
	}

	ver := ref.Version
	if ver.Semver == "" || ver.Revision < 1 {
		versions, discErr := shared.DiscoverVersionsAt(ctx, repoDir, headRev, subpath)
		if discErr != nil {
			return gitChartPin{}, discErr
		}
		if len(versions) == 0 {
			return gitChartPin{}, fmt.Errorf("%w: no versions found under %s in %s", shared.ErrNotFound, subpath, ref.Repo)
		}
		if ver.Semver != "" {
			latest, ok := shared.LatestRevision(versions, ver.Semver)
			if !ok {
				return gitChartPin{}, fmt.Errorf("%w: version %s not found under %s", shared.ErrNotFound, ver.Semver, subpath)
			}
			ver = latest
		} else {
			ver = versions[len(versions)-1]
		}
	}

	chartRel := subpath + "/" + ver.String()
	err = octogit.Checkout(ctx, repoDir, headRev)
	if err != nil {
		return gitChartPin{}, err
	}

	aliases := pinned.Aliases
	if ref.Alias != "" && !slices.Contains(aliases, ref.Alias) {
		aliases = append(aliases, ref.Alias)
	}

	return gitChartPin{
		repo:      ref.Repo,
		subpath:   subpath,
		source:    shared.SourcePin{URL: ref.CloneURL, Branch: branch, Revision: headRev, SignersHash: res.Pin, Aliases: aliases},
		version:   ver,
		chartDir:  filepath.Join(repoDir, filepath.FromSlash(chartRel)),
		refForCfg: ref.Repo + "/" + subpath,
	}, nil
}

// resolveInitOperator picks the operator for octo init: explicit flag, global
// config, first available engine, then a prompt.
func resolveInitOperator(ctx context.Context, eng *octo.Engine, destEng *octo.Engine, globalCfg config.Octoctl, targetName string, explicitOp string) (octo.Operator, string, error) {
	defaultOp := explicitOp
	if defaultOp == "" {
		defaultOp = globalCfg.Operator
	}
	if defaultOp == "" {
		for _, candidate := range operator.All(destEng) {
			if candidate.Available(ctx) {
				defaultOp = candidate.Name()
				break
			}
		}
	}
	if defaultOp == "" {
		defaultOp = "incus"
	}

	opChoice := explicitOp
	if opChoice == "" {
		var err error
		opChoice, err = eng.PromptLine("Operator (incus/podman/docker)", defaultOp)
		if err != nil {
			return nil, "", err
		}
	}

	op, err := operator.NewOperator(opChoice, destEng)
	if err != nil {
		return nil, "", err
	}

	return op, targetName + "@" + op.Name(), nil
}

// addChartToDeployment appends one chart to an existing deployment's
// compose.yaml by text insertion and writes that chart's pins. compose.cue
// deployments are refused: edit compose.cue and run `octo pull`.
func addChartToDeployment(ctx context.Context, eng *octo.Engine, opts DeployOptions) error {
	destDir, dryRun := opts.DestDir, opts.DryRun
	in, err := config.Discover(destDir, "")
	if err != nil {
		return err
	}
	if in.Format != config.FormatYAML {
		return fmt.Errorf("cannot add a chart to a compose.cue deployment; edit compose.cue and run `octo pull`")
	}

	if !dryRun {
		err = shared.VerifyDeployment(ctx, destDir)
		if err != nil {
			return err
		}
	}

	globalCfg, err := config.LoadGlobal(eng.GlobalConfigPath)
	if err != nil {
		return err
	}

	workDir := destDir
	if dryRun {
		scratch, tmpErr := os.MkdirTemp("", "octoctl-init-dryrun-*")
		if tmpErr != nil {
			return fmt.Errorf("creating dry-run scratch dir: %w", tmpErr)
		}
		defer func() { _ = os.RemoveAll(scratch) }()
		workDir = scratch
	}

	destEng := eng.Clone(workDir, nil)

	op, target, err := resolveInitOperator(ctx, eng, destEng, globalCfg, opts.TargetName, opts.ExplicitOp)
	if err != nil {
		return err
	}

	var pin *gitChartPin
	var chartDir, chartRefForConfig string
	if isLocalChartRef(opts.ChartArg) {
		resolved, resErr := resolveLocalChartDir(eng.Cwd, opts.ChartArg)
		if resErr != nil {
			return resErr
		}
		chartDir = resolved
		chartRefForConfig = localChartRefForConfig(destDir, opts.ChartArg, chartDir)
	} else {
		p, fetchErr := fetchGitChartSource(ctx, eng, opts.CacheDir, opts.Yes, opts.ChartArg, globalCfg, destDir)
		if fetchErr != nil {
			return fetchErr
		}
		pin = &p
		chartDir = p.chartDir
		chartRefForConfig = p.refForCfg
	}

	extensions, valueLines, chartVal, err := selectChart(ctx, eng, opts, chartDir, op.Name(), filepath.Base(destDir), "yaml")
	if err != nil {
		return err
	}
	filled, err := checkFilledChart(eng, chartVal, valueLines, "yaml", op.Name())
	if err != nil {
		return err
	}

	data, err := os.ReadFile(in.BaseFile)
	if err != nil {
		return fmt.Errorf("reading %s: %w", in.BaseFile, err)
	}
	data, err = appendChartEntry(data, chartRefForConfig, chartEntryYAML(chartRefForConfig, extensions, valueLines))
	if err != nil {
		return fmt.Errorf("adding the chart to %s: %w", in.BaseFile, err)
	}

	if dryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run: would add chart %s to %s (target: %s)\n", chartRefForConfig, destDir, target)
		return err
	}

	written, err := initChartSecrets(eng, destDir, target, filled, globalCfg.Age.Recipients, opts.Yes, false)
	if err != nil {
		return err
	}

	if pin != nil {
		err = shared.WriteSourcePin(destDir, pin.repo, pin.source)
		if err != nil {
			return err
		}
		written = append(written, path.Join(shared.DeploymentDir, shared.SourcesDir, pin.repo))

		// Every target renders the same compose file, so each needs the pin.
		targets := []string{target}
		entries, err := os.ReadDir(filepath.Join(destDir, shared.DeploymentDir, shared.TargetsDir))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("reading targets of %s: %w", destDir, err)
		}
		for _, entry := range entries {
			if !entry.IsDir() || entry.Name() == target {
				continue
			}
			_, err = shared.ReadTargetVersion(destDir, entry.Name(), pin.repo, pin.subpath)
			if errors.Is(err, shared.ErrNotFound) {
				targets = append(targets, entry.Name())
			} else if err != nil {
				return err
			}
		}
		for _, name := range targets {
			err = shared.WriteTargetVersion(destDir, name, pin.repo, pin.subpath, pin.version)
			if err != nil {
				return err
			}
			written = append(written, path.Join(shared.DeploymentDir, shared.TargetsDir, name, "versions", pin.repo))
		}
	}

	err = os.WriteFile(in.BaseFile, data, 0o600) //nolint:gosec // compose file path from config discovery
	if err != nil {
		return fmt.Errorf("writing %s: %w", in.BaseFile, err)
	}

	composeRel, err := filepath.Rel(destDir, in.BaseFile)
	if err != nil {
		return err
	}
	written = append(written, filepath.ToSlash(composeRel))
	_, err = shared.CommitDeployment(ctx, destDir, "init: add chart "+chartRefForConfig, written...)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(eng.Out, "added chart %s to %s (target: %s)\n", chartRefForConfig, destDir, target)
	return err
}

// appendChartEntry inserts entry (see chartEntryYAML) at the end of the
// x-octocompose.charts list as text, which keeps comments and formatting.
func appendChartEntry(data []byte, chartRef string, entry string) ([]byte, error) {
	key, charts, err := chartsNode(data)
	if err != nil {
		return nil, err
	}

	lines := strings.Split(string(data), "\n")
	insertAt := key.Line
	dash := key.Column + 1
	count := len(charts.Content)
	switch {
	case charts.Kind == yaml.SequenceNode && charts.Style&yaml.FlowStyle == 0:
		dash = charts.Column - 1
		insertAt = charts.Content[count-1].Line
		for i := insertAt; i < len(lines); i++ {
			text := strings.TrimLeft(lines[i], " ")
			if len(lines[i])-len(text) > dash && strings.TrimSpace(text) != "" {
				insertAt = i + 1
				continue
			}
			if strings.TrimSpace(text) != "" && !strings.HasPrefix(text, "#") {
				break
			}
		}
	case charts.Tag == "!!null" && charts.Value == "":
	default:
		return nil, errChartsLayout
	}

	var added []string
	for _, line := range strings.Split(strings.TrimSuffix(entry, "\n"), "\n") {
		if line != "" {
			line = strings.Repeat(" ", dash) + strings.TrimPrefix(line, "    ")
		}
		added = append(added, line)
	}
	out := []byte(strings.Join(slices.Insert(lines, insertAt, added...), "\n"))

	_, charts, err = chartsNode(out)
	if err != nil {
		return nil, err
	}
	if len(charts.Content) != count+1 {
		return nil, errChartsLayout
	}
	var last struct {
		Chart string `yaml:"chart"`
	}
	err = charts.Content[count].Decode(&last)
	if err != nil || last.Chart != chartRef {
		return nil, errChartsLayout
	}

	return out, nil
}

var errChartsLayout = errors.New("cannot extend x-octocompose.charts in place; write it as a list with each \"- chart:\" on its own line")

// chartsNode finds the key and value of x-octocompose.charts.
func chartsNode(data []byte) (*yaml.Node, *yaml.Node, error) {
	var doc yaml.Node
	err := yaml.Unmarshal(data, &doc)
	if err != nil {
		return nil, nil, fmt.Errorf("parsing compose file: %w", err)
	}

	var key *yaml.Node
	node := &doc
	if len(doc.Content) > 0 {
		node = doc.Content[0]
	}
	for _, name := range []string{"x-octocompose", "charts"} {
		if node.Kind == yaml.MappingNode && node.Style&yaml.FlowStyle != 0 {
			return nil, nil, errChartsLayout
		}
		key = nil
		for i := 0; node.Kind == yaml.MappingNode && i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == name {
				key, node = node.Content[i], node.Content[i+1]
				break
			}
		}
		if key == nil {
			return nil, nil, errors.New("no x-octocompose.charts list")
		}
	}

	return key, node, nil
}

// loadValuesFile reads a --values file and re-indents it to the values block
// of the generated compose file (8 spaces for YAML, 4 tabs for CUE, matching
// collectValuePrompts with baseLevels 2).
func loadValuesFile(eng *octo.Engine, valuesFlag string, format string) ([]string, error) {
	path := shared.ResolvePath(eng.Cwd, valuesFlag)
	data, err := os.ReadFile(path) //nolint:gosec // user-specified values file
	if err != nil {
		return nil, fmt.Errorf("reading values file %s: %w", valuesFlag, err)
	}

	indent := strings.Repeat(" ", 8)
	if format == "cue" {
		indent = strings.Repeat("\t", 4)
	}

	var lines []string
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			lines = append(lines, "")
			continue
		}
		lines = append(lines, indent+line)
	}
	return lines, nil
}

// initChartSecrets creates the chart secrets the deployment does not have yet
// and returns the paths it wrote, relative to destDir.
func initChartSecrets(eng *octo.Engine, destDir string, target string, chartVal cue.Value, configRecipients []string, assumeYes bool, dryRun bool) ([]string, error) {
	secretsVal := chartVal.LookupPath(cue.ParsePath("secrets"))
	if !secretsVal.Exists() {
		return nil, nil
	}

	iter, err := secretsVal.Fields(cue.Optional(true))
	if err != nil {
		return nil, err
	}

	type secretTask struct {
		name      string
		generate  string
		promptMsg string
	}
	var tasks []secretTask
	for iter.Next() {
		name := iter.Selector().Unquoted()
		xOcto := iter.Value().LookupPath(cue.MakePath(cue.Str("x-octocompose")))
		if !xOcto.Exists() {
			continue
		}

		_, err = os.Stat(filepath.Join(destDir, "octocompose", "secrets", name+".age"))
		if err == nil {
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("checking secret %s: %w", name, err)
		}

		var task secretTask
		task.name = name
		genVal := xOcto.LookupPath(cue.MakePath(cue.Str("generate")))
		if genVal.Exists() {
			task.generate, _ = genVal.String()
		}
		promptVal := xOcto.LookupPath(cue.MakePath(cue.Str("prompt")))
		if promptVal.Exists() {
			if promptVal.Kind() == cue.StringKind {
				task.promptMsg, _ = promptVal.String()
			} else {
				b, bErr := promptVal.Bool()
				if bErr == nil && b {
					task.promptMsg = name
				}
			}
		}
		if task.generate != "" || task.promptMsg != "" {
			tasks = append(tasks, task)
		}
	}
	if len(tasks) == 0 {
		return nil, nil
	}

	recOpts := secrets.DefaultRecipientOptions(destDir, target, configRecipients)
	loadedRecs, err := secrets.LoadRecipients(recOpts)
	if err != nil {
		return nil, err
	}
	if len(loadedRecs) == 0 {
		recDir := recOpts.DefaultDir
		if recDir == "" {
			recDir = "~/.config/octocompose/recipients"
		}
		idPath := filepath.Join(filepath.Dir(recDir), "identities", "default.key")
		recPath := filepath.Join(recDir, "default.pub")

		_, _ = fmt.Fprintf(eng.Out, "No age encryption recipients found (checked octocompose/recipients/ and %s/).\n", recDir)

		create := assumeYes
		if !create {
			ans, promptErr := eng.PromptLine(fmt.Sprintf("Generate a new age identity in %s and save its public key to %s? (y/N)", idPath, recPath), "N")
			if promptErr != nil {
				return nil, promptErr
			}
			create = strings.EqualFold(ans, "y") || strings.EqualFold(ans, "yes")
		}

		if !create {
			_, _ = fmt.Fprintf(eng.Out, "Skipped secret encryption. To configure age recipients later, either:\n")
			_, _ = fmt.Fprintf(eng.Out, "  - Add a public key (.pub) under octocompose/recipients/<name>/\n")
			_, _ = fmt.Fprintf(eng.Out, "  - Add a public key (.pub) under %s/\n", recDir)
			_, _ = fmt.Fprintf(eng.Out, "  - Or set OCTOCOMPOSE_AGE_RECIPIENTS\n")
			return nil, nil
		}

		if dryRun {
			_, _ = fmt.Fprintf(eng.Out, "dry-run: would generate age identity in %s and save public key to %s\n", idPath, recPath)
			return nil, nil
		}

		rec, createdIDPath, createdRecPath, genErr := secrets.GenerateIdentity("", "default", false)
		if genErr != nil {
			return nil, genErr
		}
		_, _ = fmt.Fprintf(eng.Out, "created age identity in %s (mode 0600, keep private)\n", createdIDPath)
		_, _ = fmt.Fprintf(eng.Out, "saved public recipient in %s\n", createdRecPath)
		loadedRecs = append(loadedRecs, secrets.LoadedRecipient{
			Recipient: rec,
			Name:      "default.pub",
			Raw:       fmt.Sprint(rec),
			Source:    createdRecPath,
		})
	}

	err = secrets.CheckRecipientMix(loadedRecs)
	if err != nil {
		return nil, err
	}

	_, _ = fmt.Fprintf(eng.Out, "Encrypting secrets for %d recipient(s):\n", len(loadedRecs))
	var written []string
	for _, lr := range loadedRecs {
		_, _ = fmt.Fprintf(eng.Out, "  - %s (%s)\n", lr.Name, lr.Source)
		if !lr.InRepo {
			pinnedRel, pinErr := secrets.PinRecipient(destDir, lr)
			if pinErr != nil {
				return nil, pinErr
			}
			written = append(written, filepath.ToSlash(pinnedRel))
			_, _ = fmt.Fprintf(eng.Out, "  pinned recipient to %s\n", pinnedRel)
		}
	}

	recipients := secrets.Recipients(loadedRecs)

	for _, task := range tasks {
		dest := filepath.Join(destDir, "octocompose", "secrets", task.name+".age")
		if task.generate != "" {
			val, genErr := secrets.GenerateSecret(task.generate)
			if genErr != nil {
				return nil, fmt.Errorf("generating secret %s: %w", task.name, genErr)
			}
			err = secrets.WriteEncryptedSecret(dest, []byte(val), recipients)
			if err != nil {
				return nil, err
			}
			written = append(written, "octocompose/secrets/"+task.name+".age")
			_, _ = fmt.Fprintf(eng.Out, "generated and encrypted octocompose/secrets/%s.age (%s)\n", task.name, task.generate)
			continue
		}

		val, promptErr := eng.PromptSecret(fmt.Sprintf("Enter %s (leave empty to skip)", task.promptMsg))
		if promptErr != nil {
			return nil, promptErr
		}
		if val == "" {
			continue
		}
		err = secrets.WriteEncryptedSecret(dest, []byte(val), recipients)
		if err != nil {
			return nil, err
		}
		written = append(written, "octocompose/secrets/"+task.name+".age")
		_, _ = fmt.Fprintf(eng.Out, "encrypted octocompose/secrets/%s.age\n", task.name)
	}

	return written, nil
}
