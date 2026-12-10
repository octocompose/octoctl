package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/token"
	"github.com/urfave/cli/v3"
	"go.yaml.in/yaml/v3"
	"golang.org/x/mod/semver"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/operator"
	"github.com/octocompose/octoctl/internal/registry"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/secrets"
	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/trust"
)

const defaultGitignore = `# Generated runtime compose files and decrypted secrets (always gitignored)
builds/

# OctoCompose pins, signers, and target state (gitignored by default).
# Teams sharing pins, signers, and encrypted target secrets in Git may remove
# this line with care; review host-specific target vars and never commit plaintext secrets.
octocompose/
`

func initCommand(eng *octo.Engine, leading globalFlags) *cli.Command {
	return &cli.Command{
		Name:      "init",
		Category:  "Deployment",
		Usage:     "Initialize a deployment from a chart, or add a target to an existing one",
		ArgsUsage: "[<chart-ref> [dir]]",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "format",
				Usage: "User config format (yaml or cue)",
			},
			&cli.StringFlag{
				Name:    "target",
				Aliases: []string{"t"},
				Usage:   "Target name and optional operator (<name>[@<op>])",
			},
			&cli.StringFlag{
				Name:    "operator",
				Aliases: []string{"o"},
				Usage:   "Compose operator (incus, nerdctl, podman, docker)",
			},
			&cli.StringFlag{
				Name:  "cache-dir",
				Usage: "Override local Git chart cache directory",
			},
			&cli.StringSliceFlag{
				Name:  "ext",
				Usage: "Chart extensions to enable (comma-separated or repeated; use \"none\" to disable defaults)",
			},
			&cli.StringFlag{
				Name:  "values",
				Usage: "Values file (YAML, or CUE with --format cue) used instead of prompting for values",
			},
			&cli.BoolFlag{
				Name:    "yes",
				Aliases: []string{"y"},
				Usage:   "Skip interactive confirmation and operator prompts",
			},
			&cli.BoolFlag{
				Name:    "force",
				Aliases: []string{"f"},
				Usage:   "Delete existing destination directory (or target dir, without <chart-ref>) before initializing",
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Preview initialization without deleting or writing files",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() == 0 {
				return initTarget(ctx, eng, leading, cmd)
			}
			if cmd.NArg() <= 2 {
				return initUserDeployment(ctx, eng, leading, cmd)
			}
			return fmt.Errorf("usage: octoctl octo init [<chart-ref> [dir]]")
		},
	}
}

func chartInitCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:      "init",
		Usage:     "Scaffold a new chart directory (or a charts monorepo root with --repo, or a vendor octo/ module with --vendor)",
		ArgsUsage: "<dir>",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "repo",
				Usage: "Scaffold a charts monorepo root (cue.mod/, signers/, library/, apps/)",
			},
			&cli.BoolFlag{
				Name:  "vendor",
				Usage: "Scaffold an octo/ module root (cue.mod/, signers/, v1.0.0/r1/) inside a vendor repo",
			},
			&cli.StringFlag{
				Name:  "module",
				Usage: "CUE module path for --repo or a standalone chart; with --vendor, defaults to <origin host>/<owner>/<repo>/octo",
				Value: "github.com/octocompose/charts",
			},
			&cli.BoolFlag{
				Name:    "force",
				Aliases: []string{"f"},
				Usage:   "Delete existing destination directory before initializing",
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Preview initialization without deleting or writing files",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() != 1 {
				return fmt.Errorf("usage: octoctl octo chart init [--repo|--vendor] <dir>")
			}
			if cmd.Bool("repo") && cmd.Bool("vendor") {
				return fmt.Errorf("--repo and --vendor are mutually exclusive")
			}
			dir := resolvePath(eng.Cwd, cmd.Args().Get(0))
			if cmd.Bool("repo") {
				return initChartsRepo(ctx, eng, dir, cmd.String("module"), cmd.Bool("force"), cmd.Bool("dry-run"))
			}
			if cmd.Bool("vendor") {
				return initVendorModule(ctx, eng, dir, cmd.String("module"), cmd.IsSet("module"), cmd.Bool("force"), cmd.Bool("dry-run"))
			}
			return initChart(ctx, eng, dir, cmd.String("module"), cmd.Bool("force"), cmd.Bool("dry-run"))
		},
	}
}

// initVendorModule scaffolds the octo/ module root inside a vendor repository:
// octo/{cue.mod,signers} plus a first chart at octo/v1.0.0/r1. The module path
// defaults to <origin host>/<owner>/<repo>/octo derived from the repo's origin
// remote. Only the octo/ subdirectory is touched, never the vendor's own tree.
func initVendorModule(ctx context.Context, eng *octo.Engine, dir string, module string, moduleSet bool, force bool, dryRun bool) error {
	octoDir := filepath.Join(dir, filepath.FromSlash(git.ModuleRootPrefix))

	info, statErr := os.Stat(octoDir)
	if statErr == nil && info.IsDir() {
		entries, readErr := os.ReadDir(octoDir)
		if readErr != nil {
			return fmt.Errorf("reading %s: %w", octoDir, readErr)
		}
		if len(entries) > 0 && !force {
			return fmt.Errorf("%s already exists and is not empty (use --force to delete and reinitialize it)", octoDir)
		}
	}

	if !moduleSet {
		urlOut, err := git.Run(ctx, dir, "remote", "get-url", "origin")
		if err != nil {
			return fmt.Errorf("deriving module path from the origin remote of %s (pass --module to set it explicitly): %w", dir, err)
		}
		host, ownerRepo := parseRepoFromGitURL(strings.TrimSpace(string(urlOut)))
		if host == "" || ownerRepo == "" {
			return fmt.Errorf("cannot derive module path from origin URL %q (pass --module <host>/<owner>/<repo>/%s)",
				strings.TrimSpace(string(urlOut)), git.ModuleRootPrefix)
		}
		module = host + "/" + ownerRepo + "/" + git.ModuleRootPrefix
	}

	if dryRun {
		_, err := fmt.Fprintf(eng.Out, "dry-run: would initialize vendor module octo/ in %s (module: %s)\n", dir, module)
		return err
	}

	if force {
		err := os.RemoveAll(octoDir) //nolint:gosec // user-sanctioned --force scope: only the octo/ subdir
		if err != nil {
			return fmt.Errorf("deleting existing %s: %w", octoDir, err)
		}
	}

	err := initChartModuleRoot(ctx, octoDir, module)
	if err != nil {
		return err
	}

	return initChart(ctx, eng, filepath.Join(octoDir, "v1.0.0", "r1"), module, false, false)
}

func chartVersionCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:      "version",
		Usage:     "Copy an existing <semver>/r<N> chart dir to a new revision or version; without <new-ver> reports open PRs, local changes, and the upstream image tag, then prompts",
		ArgsUsage: "<from-dir> [new-ver]",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:    "force",
				Aliases: []string{"f"},
				Usage:   "Delete existing destination directory before copying",
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Preview version creation without deleting or writing files",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() < 1 || cmd.NArg() > 2 {
				return fmt.Errorf("usage: octoctl octo chart version <from-dir> [new-ver]")
			}
			return runChartVersion(ctx, eng, resolvePath(eng.Cwd, cmd.Args().Get(0)), cmd.Args().Get(1), cmd.Bool("force"), cmd.Bool("dry-run"))
		},
	}
}

// runChartVersion drives `octo chart version`. With an explicit new-ver arg it
// behaves exactly like before; without one it gathers findings (open PRs for
// the app, local changes under the app dir, upstream image tag), prints them,
// and prompts for the new version and revision (defaults when stdin is piped).
func runChartVersion(ctx context.Context, eng *octo.Engine, fromDir string, newVerArg string, force bool, dryRun bool) error {
	oldVer, ok := parseTrailingVersion(fromDir)
	if !ok {
		return fmt.Errorf("%w: source directory %s must end in <semver>/r<N>", git.ErrInvalidVersion, fromDir)
	}

	if newVerArg != "" {
		newVer, destDir, err := parseNewVersionArg(fromDir, oldVer, newVerArg)
		if err != nil {
			return err
		}
		return createChartVersion(eng, fromDir, newVer, destDir, force, dryRun)
	}

	findings := gatherVersionFindings(ctx, fromDir)
	printVersionFindings(eng, findings)

	newVer := findings.defaultVersion(oldVer)
	if isInteractive(eng) {
		sem, err := eng.PromptLine("New version (semver)", newVer.Semver)
		if err != nil {
			return err
		}
		rev, err := eng.PromptLine("New revision", fmt.Sprintf("r%d", newVer.Revision))
		if err != nil {
			return err
		}
		parsed, err := git.ParseVersion(sem + "/" + rev)
		if err != nil {
			return err
		}
		if parsed.Revision < 1 {
			parsed.Revision = 1
		}
		newVer = parsed
	} else {
		_, err := fmt.Fprintf(eng.Out, "using defaults: %s\n", newVer.String())
		if err != nil {
			return err
		}
	}

	destDir := chartVersionDestDir(fromDir, newVer)
	return createChartVersion(eng, fromDir, newVer, destDir, force, dryRun)
}

// parseNewVersionArg resolves the explicit <new-ver> argument: "r<N>" means the
// same semver with a new revision (sibling dir); anything else is a
// <semver>[/r<N>] (defaults to r1) under the app dir.
func parseNewVersionArg(fromDir string, oldVer git.Version, newVerArg string) (git.Version, string, error) {
	if strings.HasPrefix(newVerArg, "r") && !strings.Contains(newVerArg, "/") {
		parsed, err := git.ParseVersion(oldVer.Semver + "/" + newVerArg)
		if err != nil {
			return git.Version{}, "", err
		}
		return parsed, filepath.Join(filepath.Dir(fromDir), newVerArg), nil
	}

	parsed, err := git.ParseVersion(newVerArg)
	if err != nil {
		return git.Version{}, "", err
	}
	if parsed.Revision < 1 {
		parsed.Revision = 1
	}
	return parsed, chartVersionDestDir(fromDir, parsed), nil
}

// chartVersionDestDir returns the destination for a new <semver>/r<N> version.
func chartVersionDestDir(fromDir string, ver git.Version) string {
	return filepath.Join(filepath.Dir(filepath.Dir(fromDir)), ver.Semver, fmt.Sprintf("r%d", ver.Revision))
}

// isInteractive reports whether eng.In is a terminal. Non-file readers (test
// strings) count as interactive so tests can drive prompts; piped os.Stdin does not.
func isInteractive(eng *octo.Engine) bool {
	f, ok := eng.In.(*os.File)
	if !ok {
		return true
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

// versionFindings collects the report shown before prompting for a new version.
type versionFindings struct {
	appPrefix   string // git-root-relative scope, e.g. "apps/myapp" or "octo"
	openPRs     []git.PRInfo
	prNote      string // set when the PR check could not run
	changes     []string
	upstream    string
	upstreamImg string
}

// gatherVersionFindings runs the three checks for the app containing fromDir.
func gatherVersionFindings(ctx context.Context, fromDir string) versionFindings {
	f := versionFindings{}

	repoRoot := findChartRepoRoot(fromDir)
	if repoRoot == "" {
		return f
	}
	gitRoot, err := gitShowToplevel(ctx, repoRoot)
	if err != nil {
		return f
	}
	modPrefix, err := filepath.Rel(gitRoot, repoRoot)
	if err != nil {
		return f
	}
	modPrefix = filepath.ToSlash(modPrefix)
	if modPrefix == "." {
		modPrefix = ""
	}

	relDir, err := filepath.Rel(repoRoot, fromDir)
	if err != nil {
		return f
	}
	gitPath := git.PrefixPath(modPrefix, filepath.ToSlash(relDir))
	_, chartDir, _, chartOK := git.ParseChartPath(gitPath)
	if chartOK && chartDir != "" {
		f.appPrefix = chartDir
	} else {
		// Vendor layout: the version dir sits directly under the module root.
		f.appPrefix = modPrefix
	}

	// Check 1: open PRs whose head branch publishes this app.
	remoteURL := ""
	urlOut, urlErr := git.Run(ctx, gitRoot, "config", "--get", "remote.origin.url")
	if urlErr == nil {
		remoteURL = strings.TrimSpace(string(urlOut))
	}
	if remoteURL == "" {
		f.prNote = "no origin remote configured"
	} else if target, resolveErr := git.ResolveForge(ctx, remoteURL, git.ForgeOpts{RequireAuth: false}); resolveErr != nil {
		f.prNote = resolveErr.Error()
	} else if prs, listErr := target.ListOpenPRs(ctx); listErr != nil {
		f.prNote = listErr.Error()
	} else {
		prPrefix := shared.PublishBranchPrefix + f.appPrefix + "/"
		for _, pr := range prs {
			if strings.HasPrefix(pr.HeadRef, prPrefix) {
				f.openPRs = append(f.openPRs, pr)
			}
		}
	}

	// Check 2: local changes under the app prefix (working tree vs remote base).
	base := "HEAD"
	if remoteURL != "" {
		base = resolveMergeBaseBranch(ctx, gitRoot, "origin", "", "")
	}
	f.changes = findLocalChanges(ctx, gitRoot, base, f.appPrefix)

	// Check 3: upstream registry tag of the chart's main image.
	if img, imgErr := chartMainImage(fromDir); imgErr == nil && img != "" {
		f.upstreamImg = img
		if tag, tagErr := registry.LatestTag(ctx, img); tagErr == nil {
			f.upstream = tag
		}
	}

	return f
}

// printVersionFindings writes the findings block to eng.Out.
func printVersionFindings(eng *octo.Engine, f versionFindings) {
	if len(f.openPRs) == 0 {
		note := "none"
		if f.prNote != "" {
			note = "unknown (" + f.prNote + ")"
		}
		_, _ = fmt.Fprintf(eng.Out, "open PRs for %s: %s\n", f.appPrefix, note)
	}
	for _, pr := range f.openPRs {
		_, _ = fmt.Fprintf(eng.Out, "open PRs for %s: #%d %s (%s -> %s) %s\n", f.appPrefix, pr.Number, pr.Title, pr.HeadRef, pr.BaseRef, pr.HTMLURL)
	}

	if len(f.changes) == 0 {
		_, _ = fmt.Fprintf(eng.Out, "local changes under %s: none\n", f.appPrefix)
	} else {
		_, _ = fmt.Fprintf(eng.Out, "local changes under %s: %s\n", f.appPrefix, strings.Join(f.changes, ", "))
	}

	if f.upstream != "" {
		_, _ = fmt.Fprintf(eng.Out, "upstream image tag: %s (%s)\n", f.upstream, f.upstreamImg)
	} else {
		_, _ = fmt.Fprintf(eng.Out, "upstream image tag: unknown\n")
	}
}

// defaultVersion picks the prompt default: the upstream tag's version with r1
// when it is newer than the chart's semver, else same semver with r<N+1>.
func (f versionFindings) defaultVersion(oldVer git.Version) git.Version {
	if f.upstream != "" && semver.IsValid(f.upstream) && semver.Compare(f.upstream, oldVer.Semver) > 0 {
		return git.Version{Semver: f.upstream, Revision: 1}
	}
	return git.Version{Semver: oldVer.Semver, Revision: oldVer.Revision + 1}
}

// findLocalChanges lists changed or untracked paths under prefix, comparing the
// working tree (including uncommitted changes) against base.
func findLocalChanges(ctx context.Context, repoDir string, base string, prefix string) []string {
	out, err := git.Run(ctx, repoDir, "diff", "--name-only", base, "--", prefix)
	if err != nil {
		return nil
	}
	changed := strings.Fields(string(out))

	untrackedOut, err := git.Run(ctx, repoDir, "ls-files", "--others", "--exclude-standard", "--", prefix)
	if err == nil {
		changed = append(changed, strings.Fields(string(untrackedOut))...)
	}

	slices.Sort(changed)
	return slices.Compact(changed)
}

// chartMainImage returns the default image of the chart's first service.
func chartMainImage(chartDir string) (string, error) {
	val, err := render.LoadChartDir(cuecontext.New(), chartDir, "", nil)
	if err != nil {
		return "", err
	}
	services := val.LookupPath(cue.MakePath(cue.Str("services")))
	if !services.Exists() {
		return "", fmt.Errorf("no services in %s", chartDir)
	}
	iter, err := services.Fields(cue.Optional(true))
	if err != nil {
		return "", err
	}
	for iter.Next() {
		img := iter.Value().LookupPath(cue.MakePath(cue.Str("image")))
		if !img.Exists() {
			continue
		}
		def, ok := img.Default()
		if !ok {
			continue
		}
		s, err := def.String()
		if err != nil || s == "" {
			continue
		}
		return s, nil
	}
	return "", fmt.Errorf("no service with a default image in %s", chartDir)
}

func prepareInitDir(eng *octo.Engine, dir string, force bool, dryRun bool) error {
	cleanDir := filepath.Clean(dir)
	info, err := os.Stat(cleanDir) //nolint:gosec // user-specified init destination dir
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("checking destination %s: %w", cleanDir, err)
		}
		if dryRun {
			return nil
		}
		return os.MkdirAll(cleanDir, 0o750) //nolint:gosec // user-specified init destination dir
	}

	empty := false
	if info.IsDir() {
		entries, readErr := os.ReadDir(cleanDir)
		if readErr != nil {
			return fmt.Errorf("reading destination %s: %w", cleanDir, readErr)
		}
		empty = len(entries) == 0
	}

	if empty {
		return nil
	}

	if !force {
		return fmt.Errorf("destination %s already exists and is not empty (use --force to delete and reinitialize)", cleanDir)
	}

	homeDir, _ := os.UserHomeDir()
	if cleanDir == string(filepath.Separator) || (homeDir != "" && cleanDir == filepath.Clean(homeDir)) {
		return fmt.Errorf("refusing to delete %s with --force", cleanDir)
	}

	if dryRun {
		_, _ = fmt.Fprintf(eng.Out, "dry-run: would delete existing %s\n", cleanDir)
		return nil
	}

	if cleanDir == filepath.Clean(eng.Cwd) {
		entries, readErr := os.ReadDir(cleanDir)
		if readErr != nil {
			return fmt.Errorf("reading destination %s: %w", cleanDir, readErr)
		}
		for _, entry := range entries {
			rmErr := os.RemoveAll(filepath.Join(cleanDir, entry.Name())) //nolint:gosec // user-specified init destination dir
			if rmErr != nil {
				return fmt.Errorf("removing %s: %w", entry.Name(), rmErr)
			}
		}
		return nil
	}

	err = os.RemoveAll(cleanDir) //nolint:gosec // user-specified init destination dir
	if err != nil {
		return fmt.Errorf("deleting existing destination %s: %w", cleanDir, err)
	}

	return os.MkdirAll(cleanDir, 0o750) //nolint:gosec // user-specified init destination dir
}

func initChartsRepo(ctx context.Context, eng *octo.Engine, dir string, module string, force bool, dryRun bool) error {
	err := prepareInitDir(eng, dir, force, dryRun)
	if err != nil {
		return err
	}
	if dryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run: would initialize charts repository in %s (module: %s)\n", dir, module)
		return err
	}

	err = initChartModuleRoot(ctx, dir, module)
	if err != nil {
		return err
	}
	for _, sub := range []string{shared.LibraryDir, shared.AppsDir} {
		err = os.MkdirAll(filepath.Join(dir, sub), 0o750)
		if err != nil {
			return fmt.Errorf("creating %s: %w", sub, err)
		}
	}

	_, err = fmt.Fprintf(eng.Out, "initialized charts repository in %s (module: %s)\n", dir, module)
	return err
}

func initChartModuleRoot(ctx context.Context, dir string, module string) error {
	for _, sub := range []string{shared.CueModDir, shared.SignersDir} {
		err := os.MkdirAll(filepath.Join(dir, sub), 0o750)
		if err != nil {
			return fmt.Errorf("creating %s: %w", sub, err)
		}
	}

	modContent := fmt.Sprintf("module: %q\nlanguage: {\n\tversion: \"v0.18.0\"\n}\n", module)
	err := os.WriteFile(filepath.Join(dir, shared.CueModDir, "module.cue"), []byte(modContent), 0o600)
	if err != nil {
		return fmt.Errorf("writing cue.mod/module.cue: %w", err)
	}

	populateGitSigner(ctx, dir)
	return nil
}

func initChart(ctx context.Context, eng *octo.Engine, dir string, module string, force bool, dryRun bool) error {
	ver, hasVer := parseTrailingVersion(dir)
	if !hasVer {
		return fmt.Errorf("%w: chart directory %s must end in <semver>/r<N> (e.g. apps/myapp/v0.1.0/r1)", git.ErrInvalidVersion, dir)
	}

	err := prepareInitDir(eng, dir, force, dryRun)
	if err != nil {
		return err
	}

	appDir := filepath.Dir(filepath.Dir(dir))
	repoRoot := findChartRepoRoot(dir)
	foundRoot := repoRoot != ""
	if !foundRoot {
		repoRoot = appDir
	}

	// A chart sitting at the module root (vendor octo/ layout) takes its name
	// from the repository directory, not from the octo/ folder itself.
	chartName := sanitizeChartName(filepath.Base(appDir))
	relApp, relErr := filepath.Rel(repoRoot, appDir)
	if foundRoot && relErr == nil && relApp == "." {
		chartName = sanitizeChartName(filepath.Base(filepath.Dir(repoRoot)))
	}
	if dryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run: would initialize chart %s (%s) in %s\n", chartName, ver.String(), dir)
		return err
	}

	maintainer := gitConfigValue(ctx, "", "user.name")
	if maintainer == "" {
		maintainer = "maintainer"
	}

	if !foundRoot {
		err = initChartModuleRoot(ctx, repoRoot, module)
		if err != nil {
			return err
		}
	}

	err = os.MkdirAll(filepath.Join(dir, "examples", "default"), 0o750)
	if err != nil {
		return fmt.Errorf("creating chart dir %s: %w", dir, err)
	}

	relApp, err = filepath.Rel(repoRoot, appDir)
	if err != nil {
		relApp = chartName
	}
	repoMod := readCueModulePath(repoRoot)
	if repoMod == "" {
		repoMod = module
	}
	chartRef := strings.TrimRight(repoMod, "/") + "/" + filepath.ToSlash(relApp)
	if relApp == "." {
		chartRef = repoMod
	}

	appVersion := strings.TrimPrefix(ver.Semver, "v")
	files := map[string]string{
		"chart.cue": fmt.Sprintf("package %s\n\nmeta: {\n\tname:        %q\n\tappVersion:  %q\n\tdescription: %q\n\tmaintainers: [%q]\n}\n",
			chartName, chartName, appVersion, chartName+" chart", maintainer),
		"config.cue": fmt.Sprintf("package %s\n\nvalues: {\n\tport: *8080 | int & >0 & <=65535\n}\n", chartName),
		"services.cue": fmt.Sprintf("package %s\n\nservices: {\n\tapp: {\n\t\timage:   *\"docker.io/library/nginx:1.27\" | string\n\t\trestart: *\"always\" | string\n\t\tports:   [\"\\(values.port):80\"]\n\t}\n}\n",
			chartName),
		filepath.Join("examples", "default", "values.yaml"): "port: 8080\n",
	}

	for rel, content := range files {
		dest := filepath.Join(dir, rel)
		err = os.WriteFile(dest, []byte(content), 0o600)
		if err != nil {
			return fmt.Errorf("writing %s: %w", dest, err)
		}
	}

	err = validateChartExamples(ctx, eng, dir, chartRef+"@"+ver.String())
	if err != nil {
		return fmt.Errorf("validating scaffolded chart: %w", err)
	}

	_, err = fmt.Fprintf(eng.Out, "initialized chart %s (%s) in %s\n", chartName, ver.String(), dir)
	return err
}

// createChartVersion copies fromDir to destDir as newVer, rewriting appVersion
// when the semver changed, and validates the copy.
func createChartVersion(eng *octo.Engine, fromDir string, newVer git.Version, destDir string, force bool, dryRun bool) error {
	oldVer, ok := parseTrailingVersion(fromDir)
	if !ok {
		return fmt.Errorf("%w: source directory %s must end in <semver>/r<N>", git.ErrInvalidVersion, fromDir)
	}

	err := prepareInitDir(eng, destDir, force, dryRun)
	if err != nil {
		return err
	}
	if dryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run: would create chart version %s at %s\n", newVer.String(), destDir)
		return err
	}

	err = os.CopyFS(destDir, os.DirFS(fromDir))
	if err != nil {
		return fmt.Errorf("copying %s to %s: %w", fromDir, destDir, err)
	}

	if newVer.Semver != oldVer.Semver {
		oldAppVer := strings.TrimPrefix(oldVer.Semver, "v")
		newAppVer := strings.TrimPrefix(newVer.Semver, "v")

		destRoot, openErr := os.OpenRoot(destDir)
		if openErr != nil {
			return openErr
		}
		defer func() { _ = destRoot.Close() }()

		for _, name := range []string{"chart.cue", "services.cue"} {
			data, readErr := destRoot.ReadFile(name)
			if readErr != nil {
				continue
			}
			updated := strings.ReplaceAll(string(data), oldAppVer, newAppVer)
			err = destRoot.WriteFile(name, []byte(updated), 0o600)
			if err != nil {
				return fmt.Errorf("updating %s: %w", name, err)
			}
		}
	}

	err = validateChartDir(destDir)
	if err != nil {
		return fmt.Errorf("validating new version %s: %w", destDir, err)
	}

	_, err = fmt.Fprintf(eng.Out, "created chart version %s at %s\n", newVer.String(), destDir)
	return err
}

func initUserDeployment(ctx context.Context, eng *octo.Engine, leading globalFlags, cmd *cli.Command) error {
	chartArg := cmd.Args().Get(0)
	destDir := eng.Cwd
	if cmd.NArg() == 2 {
		destDir = resolvePath(eng.Cwd, cmd.Args().Get(1))
	}

	targetName, explicitOp, err := parseInitTargetFlags(leading, cmd)
	if err != nil {
		return err
	}

	force := cmd.Bool("force")
	dryRun := cmd.Bool("dry-run")

	// A destination that already has a compose file is an existing deployment:
	// adding a chart instead of refusing (or wiping with --force).
	if !force {
		_, discErr := config.Discover(destDir, "")
		if discErr == nil {
			return addChartToDeployment(ctx, eng, cmd, destDir, targetName, explicitOp, dryRun)
		} else if !errors.Is(discErr, config.ErrNotFound) {
			return discErr
		}
	}

	err = prepareInitDir(eng, destDir, force, dryRun)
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

	globalCfg, err := config.LoadGlobal(eng.GlobalConfigPath)
	if err != nil {
		return err
	}

	var chartDir string
	var chartRefForConfig string
	var pin *gitChartPin

	if isLocalChartRef(chartArg) {
		chartDir = resolvePath(eng.Cwd, chartArg)
		chartRefForConfig = localChartRefForConfig(destDir, chartArg, chartDir)
	} else {
		p, fetchErr := fetchGitChartSource(ctx, eng, workDir, cmd, chartArg, globalCfg)
		if fetchErr != nil {
			return fetchErr
		}
		pin = &p
		chartDir = p.chartDir
		chartRefForConfig = p.refForCfg
	}

	// Format, project name, target, and operator selection.
	formatChoice := strings.ToLower(strings.TrimSpace(cmd.String("format")))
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

	destEng := octo.NewEngine(workDir, nil)
	destEng.In = eng.In
	destEng.Out = eng.Out
	destEng.Err = eng.Err
	destEng.GlobalConfigPath = eng.GlobalConfigPath

	op, target, err := resolveInitOperator(ctx, eng, destEng, globalCfg, targetName, explicitOp)
	if err != nil {
		return err
	}

	if !cmd.Bool("yes") {
		err = op.Init(ctx, target)
		if err != nil {
			return err
		}
	}

	err = os.MkdirAll(destEng.TargetDir(target), 0o750) //nolint:gosec // user-supplied target name
	if err != nil {
		return fmt.Errorf("creating target dir %s: %w", destEng.TargetDir(target), err)
	}

	if pin != nil {
		err = git.WriteSourcePin(workDir, pin.repo, pin.source)
		if err != nil {
			return err
		}
		err = git.WriteTargetVersion(workDir, target, pin.repo, pin.subpath, pin.version)
		if err != nil {
			return err
		}
	}

	// Resolve optional chart extensions and walk effective values and secrets schemas.
	cueCtx := cuecontext.New()
	discoveredExts, err := render.DiscoverExtensions(chartDir)
	if err != nil {
		return err
	}

	extFlag := cmd.StringSlice("ext")
	var selectedExts []string
	var chartVal cue.Value

	if len(discoveredExts) > 0 || len(extFlag) > 0 {
		if len(discoveredExts) == 0 {
			return fmt.Errorf("chart %s defines no extensions", chartArg)
		}

		if len(extFlag) > 0 {
			selectedExts, err = parseExtensionSelection(extFlag, discoveredExts)
			if err != nil {
				return err
			}
			chartVal, err = render.LoadChartDir(cueCtx, chartDir, op.Name(), selectedExts)
			if err != nil {
				return err
			}
		} else {
			baseVal, loadErr := render.LoadChartDir(cueCtx, chartDir, op.Name(), nil)
			if loadErr != nil {
				return loadErr
			}

			selectedExts, err = selectInitExtensions(eng, baseVal, discoveredExts, cmd.Bool("yes"))
			if err != nil {
				return err
			}

			if len(selectedExts) > 0 {
				chartVal, err = render.LoadChartDir(cueCtx, chartDir, op.Name(), selectedExts)
				if err != nil {
					return err
				}
			} else {
				chartVal = baseVal
			}
		}
	} else {
		chartVal, err = render.LoadChartDir(cueCtx, chartDir, op.Name(), nil)
		if err != nil {
			return err
		}
	}

	var valueLines []string
	valuesFlag := cmd.String("values")
	if valuesFlag != "" {
		valueLines, err = loadValuesFile(eng, valuesFlag, formatChoice)
		if err != nil {
			return err
		}
		// Validate before writing: render the values against the chart once, so
		// a bad values file fails here with the chart's own error.
		err = validateValuesExample(ctx, chartDir, render.ChartExample{
			Name: projectName,
			Kind: render.ExampleValues,
			Path: resolvePath(eng.Cwd, valuesFlag),
		})
		if err != nil {
			return fmt.Errorf("invalid values file %s: %w", valuesFlag, err)
		}
	} else {
		valuesVal := chartVal.LookupPath(cue.ParsePath("values"))
		if valuesVal.Exists() {
			err = collectValuePrompts(eng, valuesVal, nil, 2, formatChoice, &valueLines, false, map[string]string{})
			if err != nil {
				return err
			}
		}
	}

	destRoot, err := os.OpenRoot(workDir)
	if err != nil {
		return fmt.Errorf("opening deployment dir %s: %w", workDir, err)
	}
	defer func() { _ = destRoot.Close() }()

	if formatChoice == "yaml" {
		err = writeInitComposeYAML(destRoot, chartArg, projectName, chartRefForConfig, selectedExts, valueLines)
	} else {
		err = writeInitComposeCUE(destRoot, chartArg, projectName, chartRefForConfig, selectedExts, valueLines)
	}
	if err != nil {
		return err
	}

	err = initChartSecrets(eng, workDir, target, chartVal, globalCfg.Age.Recipients, cmd.Bool("yes"), dryRun)
	if err != nil {
		return err
	}

	err = destRoot.WriteFile(".gitignore", []byte(defaultGitignore), 0o600)
	if err != nil {
		return fmt.Errorf("writing .gitignore: %w", err)
	}

	if dryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run: would initialize deployment in %s (target: %s)\n", destDir, target)
		return err
	}

	_, err = fmt.Fprintf(eng.Out, "initialized deployment in %s (target: %s)\n", destDir, target)
	return err
}

// initTarget adds one octocompose/targets/<name>@<op>/ target to the deployment
// in eng.Cwd. It never touches the compose file, secrets/, signers, recipients,
// sources, or other targets; chart version pins are copied, not verified - that
// stays with up/upgrade.
func initTarget(ctx context.Context, eng *octo.Engine, leading globalFlags, cmd *cli.Command) error {
	if cmd.String("format") != "" || len(cmd.StringSlice("ext")) > 0 || cmd.String("cache-dir") != "" || cmd.String("values") != "" {
		return fmt.Errorf("--format, --ext, --cache-dir, and --values require <chart-ref>")
	}

	_, err := config.Discover(eng.Cwd, "")
	if err != nil {
		if errors.Is(err, config.ErrNotFound) {
			return fmt.Errorf("no deployment in %s (pass <chart-ref> [dir] to create one): %w", eng.Cwd, err)
		}
		return err
	}

	name, opArg, err := parseInitTargetFlags(leading, cmd)
	if err != nil {
		return err
	}

	dryRun := cmd.Bool("dry-run")
	workDir := eng.Cwd
	if dryRun {
		scratch, tmpErr := os.MkdirTemp("", "octoctl-init-dryrun-*")
		if tmpErr != nil {
			return fmt.Errorf("creating dry-run scratch dir: %w", tmpErr)
		}
		defer func() { _ = os.RemoveAll(scratch) }()
		workDir = scratch
	}

	destEng := octo.NewEngine(workDir, nil)
	destEng.In = eng.In
	destEng.Out = eng.Out
	destEng.Err = eng.Err
	destEng.GlobalConfigPath = eng.GlobalConfigPath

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
		opChoice, err = eng.PromptLine("Operator (incus/nerdctl/podman/docker)", defaultOp)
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
		if !cmd.Bool("force") {
			return fmt.Errorf("target %s already exists (use --force to reinitialize)", target)
		}
		if dryRun {
			_, err = fmt.Fprintf(eng.Out, "dry-run: would delete %s\n", targetDir)
			if err != nil {
				return err
			}
		} else {
			err = os.RemoveAll(targetDir) //nolint:gosec // user-supplied target name
			if err != nil {
				return fmt.Errorf("deleting target dir %s: %w", targetDir, err)
			}
		}
	}

	if !cmd.Bool("yes") {
		err = op.Init(ctx, target)
		if err != nil {
			return err
		}
	}

	err = os.MkdirAll(destEng.TargetDir(target), 0o750) //nolint:gosec // user-supplied target name
	if err != nil {
		return fmt.Errorf("creating target dir %s: %w", destEng.TargetDir(target), err)
	}

	pins, err := git.ListSourcePins(eng.Cwd)
	if err != nil {
		return err
	}
	for repo := range pins {
		versions, listErr := git.ListTargetVersions(eng.Cwd, repo)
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
			err = git.WriteTargetVersion(workDir, target, repo, subpath, ver)
			if err != nil {
				return err
			}
		}
	}

	if dryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run: would initialize target %s in %s\n", target, eng.Cwd)
	} else {
		_, err = fmt.Fprintf(eng.Out, "initialized target %s in %s\n", target, eng.Cwd)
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
func highestTargetVersion(versions []git.TargetVersion, subpath string, name string) (git.Version, bool) {
	var best git.Version
	found := false
	for _, tv := range versions {
		if tv.Subpath != subpath {
			continue
		}
		if name != "" && !strings.HasPrefix(tv.Target, name+"@") {
			continue
		}
		if !found || git.CompareVersion(tv.Version, best) > 0 {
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
	source    git.SourcePin
	version   git.Version
	chartDir  string
	refForCfg string
}

// isLocalChartRef reports whether a chart argument is a local path rather than a Git ref.
func isLocalChartRef(chartArg string) bool {
	return chartArg == "." || chartArg == ".." ||
		strings.HasPrefix(chartArg, "./") || strings.HasPrefix(chartArg, "../") ||
		filepath.IsAbs(chartArg)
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

// fetchGitChartSource syncs and verifies a Git chart ref, records its signers
// under workDir, and resolves the version to pin.
func fetchGitChartSource(ctx context.Context, eng *octo.Engine, workDir string, cmd *cli.Command, chartArg string, globalCfg config.Octoctl) (gitChartPin, error) {
	ref, err := git.ResolveRef(ctx, chartArg, globalCfg.Repos.Rewrite)
	if err != nil {
		return gitChartPin{}, err
	}

	cacheDir := cmd.String("cache-dir")
	if cacheDir == "" {
		envCacheDir, _ := os.LookupEnv("OCTOCOMPOSE_CACHE_DIR")
		cacheDir = strings.TrimSpace(envCacheDir)
	}
	if cacheDir == "" {
		cacheDir, err = git.DefaultCacheDir()
		if err != nil {
			return gitChartPin{}, err
		}
	}

	cloneURL := git.ResolveCloneURL(ref.Repo, globalCfg.Repos.Rewrite)
	repoDir, branch, headRev, err := git.Sync(ctx, cacheDir, ref.Repo, cloneURL, "")
	if err != nil {
		return gitChartPin{}, err
	}

	modPrefix, err := git.DetectModuleRoot(ctx, repoDir, headRev)
	if err != nil {
		return gitChartPin{}, fmt.Errorf("detecting module root in %s: %w", ref.Repo, err)
	}

	verified, repoSigners, err := trust.VerifyRepoAt(ctx, repoDir, headRev, modPrefix)
	if err != nil {
		return gitChartPin{}, fmt.Errorf("verifying chart repo trust chain: %w", err)
	}

	signersHash, err := git.TreeHash(ctx, repoDir, headRev, git.PrefixPath(modPrefix, shared.SignersDir))
	if err != nil {
		return gitChartPin{}, fmt.Errorf("reading signers tree hash: %w", err)
	}

	_, _ = fmt.Fprintf(eng.Out, "Commit %s signed by %s\n", shortRev(headRev), verified.Fingerprint)
	if !cmd.Bool("yes") {
		ans, promptErr := eng.PromptLine(fmt.Sprintf("Trust signers from %s/signers/? (y/N)", ref.Repo), "N")
		if promptErr != nil {
			return gitChartPin{}, promptErr
		}
		if !strings.EqualFold(ans, "y") && !strings.EqualFold(ans, "yes") {
			return gitChartPin{}, fmt.Errorf("aborted: chart signers not trusted")
		}
	}

	err = trust.ReplaceSigners(trust.SignersDir(workDir, ref.Repo), repoSigners)
	if err != nil {
		return gitChartPin{}, err
	}

	// A bare ref (empty subpath) resolves into the vendor namespace octo/.
	subpath := ref.Subpath
	if subpath == "" {
		subpath = git.ModuleRootPrefix
	}

	ver := ref.Version
	if ver.Semver == "" || ver.Revision < 1 {
		versions, discErr := git.DiscoverVersionsAt(ctx, repoDir, headRev, subpath)
		if discErr != nil {
			return gitChartPin{}, discErr
		}
		if len(versions) == 0 {
			return gitChartPin{}, fmt.Errorf("%w: no versions found under %s in %s", git.ErrNotFound, subpath, ref.Repo)
		}
		if ver.Semver != "" {
			latest, ok := git.LatestRevision(versions, ver.Semver)
			if !ok {
				return gitChartPin{}, fmt.Errorf("%w: version %s not found under %s", git.ErrNotFound, ver.Semver, subpath)
			}
			ver = latest
		} else {
			ver = versions[len(versions)-1]
		}
	}

	chartRel := subpath + "/" + ver.String()
	err = git.Checkout(ctx, repoDir, headRev, chartRel)
	if err != nil {
		return gitChartPin{}, err
	}

	var aliases []string
	if ref.Alias != "" {
		aliases = []string{ref.Alias}
	}

	return gitChartPin{
		repo:      ref.Repo,
		subpath:   subpath,
		source:    git.SourcePin{URL: ref.CloneURL, Branch: branch, Revision: headRev, SignersHash: signersHash, Aliases: aliases},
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
		opChoice, err = eng.PromptLine("Operator (incus/nerdctl/podman/docker)", defaultOp)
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
func addChartToDeployment(ctx context.Context, eng *octo.Engine, cmd *cli.Command, destDir string, targetName string, explicitOp string, dryRun bool) error {
	chartArg := cmd.Args().Get(0)

	in, err := config.Discover(destDir, "")
	if err != nil {
		return err
	}
	if in.Format != config.FormatYAML {
		return fmt.Errorf("cannot add a chart to a compose.cue deployment; edit compose.cue and run `octo pull`")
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

	destEng := octo.NewEngine(workDir, nil)
	destEng.In = eng.In
	destEng.Out = eng.Out
	destEng.Err = eng.Err
	destEng.GlobalConfigPath = eng.GlobalConfigPath

	_, target, err := resolveInitOperator(ctx, eng, destEng, globalCfg, targetName, explicitOp)
	if err != nil {
		return err
	}

	var pin *gitChartPin
	var chartRefForConfig string
	if isLocalChartRef(chartArg) {
		chartDir := resolvePath(eng.Cwd, chartArg)
		chartRefForConfig = localChartRefForConfig(destDir, chartArg, chartDir)
	} else {
		p, fetchErr := fetchGitChartSource(ctx, eng, workDir, cmd, chartArg, globalCfg)
		if fetchErr != nil {
			return fetchErr
		}
		pin = &p
		chartRefForConfig = p.refForCfg
	}

	if dryRun {
		_, err = fmt.Fprintf(eng.Out, "dry-run: would add chart %s to %s (target: %s)\n", chartRefForConfig, destDir, target)
		return err
	}

	if pin != nil {
		err = git.WriteSourcePin(destDir, pin.repo, pin.source)
		if err != nil {
			return err
		}
		err = git.WriteTargetVersion(destDir, target, pin.repo, pin.subpath, pin.version)
		if err != nil {
			return err
		}
	}

	err = appendChartEntry(in.BaseFile, chartRefForConfig)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(eng.Out, "added chart %s to %s (target: %s)\n", chartRefForConfig, destDir, target)
	return err
}

// appendChartEntry inserts one "- chart: <ref>" line at the end of the
// x-octocompose.charts sequence in a compose.yaml file, preserving the
// file's comments and formatting.
func appendChartEntry(composeFile string, chartRef string) error {
	data, err := os.ReadFile(composeFile)
	if err != nil {
		return fmt.Errorf("reading %s: %w", composeFile, err)
	}

	lines := strings.Split(string(data), "\n")
	chartsIdx := -1
	inXOcto := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(trimmed, "#") {
			inXOcto = trimmed == "x-octocompose:"
		}
		if inXOcto && trimmed == "charts:" {
			chartsIdx = i
			break
		}
	}
	if chartsIdx == -1 {
		return fmt.Errorf("no x-octocompose.charts list in %s", composeFile)
	}

	insertAt := chartsIdx + 1
	for i := chartsIdx + 1; i < len(lines); i++ {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			continue
		}
		// The charts block runs until the first line indented less than 4 spaces.
		if !strings.HasPrefix(line, "    ") {
			break
		}
		insertAt = i + 1
	}

	entry := "    - chart: " + formatPromptedValue(chartRef, cue.StringKind, "yaml")
	lines = append(lines[:insertAt], append([]string{entry}, lines[insertAt:]...)...)

	err = os.WriteFile(composeFile, []byte(strings.Join(lines, "\n")), 0o600) //nolint:gosec // compose file path from config discovery
	if err != nil {
		return fmt.Errorf("writing %s: %w", composeFile, err)
	}
	return nil
}

// parseInitTargetFlags resolves the merged --target/--operator flags for octo
// init. A named target carries its operator as --target <name>@<op>; --operator
// serves the default name only, so giving both is an error.
func parseInitTargetFlags(leading globalFlags, cmd *cli.Command) (string, string, error) {
	targetArg, operatorArg, err := mergeOctoFlags(leading, cmd)
	if err != nil {
		return "", "", err
	}
	if targetArg != "" && operatorArg != "" {
		return "", "", fmt.Errorf("cannot combine --target and --operator (use --target <name>@<operator>)")
	}

	return octo.ParseTargetArg(targetArg, operatorArg)
}

// loadValuesFile reads a --values file and re-indents it to the values block
// of the generated compose file (8 spaces for YAML, 4 tabs for CUE, matching
// collectValuePrompts with baseLevels 2).
func loadValuesFile(eng *octo.Engine, valuesFlag string, format string) ([]string, error) {
	path := resolvePath(eng.Cwd, valuesFlag)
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

// collectValuePrompts walks the chart values schema, prompting for required
// fields; baseLevels is the extra nesting of the values block (2 under
// charts[0].values). commentAll emits every field commented without prompting.
// answers records the effective scalar value of every visited field (keyed by
// path without the "values." prefix) so @init(on="values.a.b") can gate
// prompting: a field whose "on" path was already answered with a value other
// than "true" is emitted commented instead of prompted.
func collectValuePrompts(eng *octo.Engine, val cue.Value, path []string, baseLevels int, format string, lines *[]string, commentAll bool, answers map[string]string) error {
	iter, err := val.Fields(cue.Optional(true))
	if err != nil {
		return err
	}

	indent := strings.Repeat("  ", baseLevels+len(path)+2)
	if format == "cue" {
		indent = strings.Repeat("\t", baseLevels+len(path)+2)
	}

	type field struct {
		name string
		fv   cue.Value
	}
	var fields []field
	for iter.Next() {
		fields = append(fields, field{name: iter.Selector().Unquoted(), fv: iter.Value()})
	}

	emit := func(f field) error {
		name := f.name
		fv := f.fv
		childPath := append(append([]string(nil), path...), name)
		label := "values." + strings.Join(childPath, ".")

		// @init(on="values.x.y") gates this field on an already-answered value.
		fieldCommentAll := commentAll
		dep, hasDep := initOnAttr(fv)
		if hasDep && !commentAll {
			v, answered := answers[strings.TrimPrefix(dep, "values.")]
			if answered && !strings.EqualFold(v, "true") {
				fieldCommentAll = true
			}
		}

		if fv.Kind() == cue.StructKind {
			var childLines []string
			err = collectValuePrompts(eng, fv, childPath, baseLevels, format, &childLines, fieldCommentAll, answers)
			if err != nil {
				return err
			}
			if len(childLines) == 0 {
				return nil
			}

			allCommented := true
			for _, cl := range childLines {
				if !strings.HasPrefix(strings.TrimSpace(cl), "#") && !strings.HasPrefix(strings.TrimSpace(cl), "//") {
					allCommented = false
					break
				}
			}

			if format == "yaml" {
				if allCommented {
					*lines = append(*lines, fmt.Sprintf("%s# %s:", indent, name))
				} else {
					*lines = append(*lines, fmt.Sprintf("%s%s:", indent, name))
				}
				*lines = append(*lines, childLines...)
			} else {
				if allCommented {
					*lines = append(*lines, fmt.Sprintf("%s// %s: {", indent, name))
					*lines = append(*lines, childLines...)
					*lines = append(*lines, fmt.Sprintf("%s// }", indent))
				} else {
					*lines = append(*lines, fmt.Sprintf("%s%s: {", indent, name))
					*lines = append(*lines, childLines...)
					*lines = append(*lines, fmt.Sprintf("%s}", indent))
				}
			}
			return nil
		}

		forcePrompt, attrDefault := initPromptAttr(fv)
		defVal, hasDef := fv.Default()
		if hasDef && defVal.IsConcrete() {
			answers[strings.TrimPrefix(label, "values.")] = formatScalarValue(defVal, "yaml")
		}
		if fieldCommentAll {
			rendered := ""
			if hasDef && defVal.IsConcrete() {
				rendered = formatScalarValue(defVal, format)
			}
			if format == "yaml" {
				*lines = append(*lines, fmt.Sprintf("%s# %s: %s", indent, name, rendered))
			} else {
				*lines = append(*lines, fmt.Sprintf("%s// %s: %s", indent, name, rendered))
			}
			return nil
		}
		if hasDef && defVal.IsConcrete() && !forcePrompt {
			rendered := formatScalarValue(defVal, format)
			if format == "yaml" {
				*lines = append(*lines, fmt.Sprintf("%s# %s: %s", indent, name, rendered))
			} else {
				*lines = append(*lines, fmt.Sprintf("%s// %s: %s", indent, name, rendered))
			}
			return nil
		}
		if fv.IsConcrete() {
			answers[strings.TrimPrefix(label, "values.")] = formatScalarValue(fv, "yaml")
			if !forcePrompt {
				return nil
			}
		}

		promptDefault := attrDefault
		kind := fv.IncompleteKind()
		if hasDef && defVal.IsConcrete() {
			if promptDefault == "" {
				promptDefault = formatScalarValue(defVal, "yaml")
			}
			kind = defVal.Kind()
		}

		for _, doc := range fv.Doc() {
			for _, line := range strings.Split(strings.TrimSpace(doc.Text()), "\n") {
				t := strings.TrimSpace(line)
				if t != "" {
					_, _ = fmt.Fprintf(eng.Out, "# %s\n", t)
				}
			}
		}
		input, promptErr := eng.PromptLine(label, promptDefault, stringOptions(fv)...)
		if promptErr != nil {
			return promptErr
		}
		// PromptLine returns the default for a blank line, so "" and '' are the
		// escape hatches for clearing a pre-filled string default.
		if kind == cue.StringKind && isExplicitEmpty(input) {
			input = ""
		}
		formatted := formatPromptedValue(input, kind, format)
		answers[strings.TrimPrefix(label, "values.")] = input
		*lines = append(*lines, fmt.Sprintf("%s%s: %s", indent, name, formatted))
		return nil
	}

	// Defer fields whose @init(on=...) dependency is not answered yet, so
	// gating does not depend on CUE's lexical field order.
	pending := fields
	for len(pending) > 0 {
		var deferred []field
		for _, f := range pending {
			dep, hasDep := initOnAttr(f.fv)
			_, answered := answers[strings.TrimPrefix(dep, "values.")]
			if hasDep && !answered {
				deferred = append(deferred, f)
				continue
			}
			err = emit(f)
			if err != nil {
				return err
			}
		}
		if len(deferred) == len(pending) {
			// No dependency was answered in this sweep (missing or non-scalar
			// "on" path); emit the rest without gating.
			for _, f := range deferred {
				err = emit(f)
				if err != nil {
					return err
				}
			}
			break
		}
		pending = deferred
	}

	return nil
}

// isExplicitEmpty reports whether a prompt answer asks for an explicitly empty
// string. A blank line keeps the default, so an explicit empty value is entered
// as a pair of double or single quotes.
func isExplicitEmpty(input string) bool {
	return input == `""` || input == "''"
}

// stringOptions lists the string branches of a disjunction like
// *"cpu" | "nvenc" | "vaapi", so prompts can show the allowed choices.
// Returns nil for non-strings and plain (non-disjunction) strings.
func stringOptions(v cue.Value) []string {
	if v.IncompleteKind() != cue.StringKind {
		return nil
	}
	var opts []string
	collectStringOptions(v.Syntax(cue.Raw()), &opts)
	// A disjunction like *"cpu" | "cpu" | "nvenc" lists the default branch
	// twice in the AST; dedupe while preserving order.
	seen := map[string]bool{}
	uniq := opts[:0]
	for _, o := range opts {
		if !seen[o] {
			seen[o] = true
			uniq = append(uniq, o)
		}
	}
	if len(uniq) < 2 {
		return nil
	}
	return uniq
}

func collectStringOptions(n ast.Node, opts *[]string) {
	switch n := n.(type) {
	case *ast.BinaryExpr:
		if n.Op == token.OR {
			collectStringOptions(n.X, opts)
			collectStringOptions(n.Y, opts)
		}
	case *ast.UnaryExpr:
		if n.Op == token.MUL { // default marker inside a disjunction
			collectStringOptions(n.X, opts)
		}
	case *ast.BasicLit:
		if n.Kind == token.STRING {
			s, err := strconv.Unquote(n.Value)
			if err == nil {
				*opts = append(*opts, s)
			}
		}
	}
}

func initPromptAttr(fv cue.Value) (bool, string) {
	attr := fv.Attribute("init")
	if attr.Err() != nil {
		return false, ""
	}

	forcePrompt := false
	def := ""
	for i := 0; i < attr.NumArgs(); i++ {
		key, val := attr.Arg(i)
		if key == "prompt" && val == "" {
			forcePrompt = true
		}
		if key == "default" {
			return true, val
		}
	}

	return forcePrompt, def
}

// initOnAttr returns the @init(on="values.x.y") path of a field, if any.
func initOnAttr(fv cue.Value) (string, bool) {
	attr := fv.Attribute("init")
	if attr.Err() != nil {
		return "", false
	}
	for i := 0; i < attr.NumArgs(); i++ {
		key, val := attr.Arg(i)
		if key == "on" {
			return val, true
		}
	}
	return "", false
}

func formatScalarValue(v cue.Value, format string) string {
	switch v.Kind() {
	case cue.StringKind:
		s, _ := v.String()
		if format == "cue" {
			return strconv.Quote(s)
		}
		return s
	case cue.IntKind:
		n, _ := v.Int64()
		return strconv.FormatInt(n, 10)
	case cue.BoolKind:
		b, _ := v.Bool()
		return strconv.FormatBool(b)
	default:
		return fmt.Sprint(v)
	}
}

func formatPromptedValue(input string, kind cue.Kind, format string) string {
	if kind == cue.IntKind || kind == cue.BoolKind {
		return input
	}
	if format == "cue" {
		return strconv.Quote(input)
	}
	if strings.ContainsAny(input, ":#{}[]&*!|>'\"%@`") || input == "" {
		return strconv.Quote(input)
	}

	return input
}

func writeInitComposeYAML(destRoot *os.Root, rawRef string, project string, chartRef string, extensions []string, valueLines []string) error {
	var buf strings.Builder
	fmt.Fprintf(&buf, "# Generated by: octoctl octo init %s\n", rawRef)
	fmt.Fprintf(&buf, "name: %s\n\n", project)
	buf.WriteString("x-octocompose:\n")
	buf.WriteString("  charts:\n")
	fmt.Fprintf(&buf, "    - chart: %s\n", formatPromptedValue(chartRef, cue.StringKind, "yaml"))
	if len(extensions) > 0 {
		buf.WriteString("      extensions:\n")
		for _, ext := range extensions {
			fmt.Fprintf(&buf, "        - %s\n", formatPromptedValue(ext, cue.StringKind, "yaml"))
		}
	}
	// A values: key with only commented lines parses as null and fails #XTopLevel validation.
	if hasUncommentedLine(valueLines) {
		buf.WriteString("      values:\n")
		for _, line := range valueLines {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}

	return destRoot.WriteFile("compose.yaml", []byte(buf.String()), 0o600)
}

func hasUncommentedLine(lines []string) bool {
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, "//") {
			return true
		}
	}

	return false
}

func writeInitComposeCUE(destRoot *os.Root, rawRef string, project string, chartRef string, extensions []string, valueLines []string) error {
	var buf strings.Builder
	fmt.Fprintf(&buf, "// Generated by: octoctl octo init %s\n", rawRef)
	buf.WriteString("package stack\n\n")
	fmt.Fprintf(&buf, "name: %q\n\n", project)
	buf.WriteString("\"x-octocompose\": {\n")
	buf.WriteString("\tcharts: [\n")
	buf.WriteString("\t\t{\n")
	fmt.Fprintf(&buf, "\t\t\tchart: %q\n", chartRef)
	if len(extensions) > 0 {
		buf.WriteString("\t\t\textensions: [\n")
		for _, ext := range extensions {
			fmt.Fprintf(&buf, "\t\t\t\t%q,\n", ext)
		}
		buf.WriteString("\t\t\t]\n")
	}
	if hasUncommentedLine(valueLines) {
		buf.WriteString("\t\t\tvalues: {\n")
		for _, line := range valueLines {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
		buf.WriteString("\t\t\t}\n")
	}
	buf.WriteString("\t\t},\n")
	buf.WriteString("\t]\n")
	buf.WriteString("}\n")

	return destRoot.WriteFile("compose.cue", []byte(buf.String()), 0o600)
}

func initChartSecrets(eng *octo.Engine, destDir string, target string, chartVal cue.Value, configRecipients []string, assumeYes bool, dryRun bool) error {
	secretsVal := chartVal.LookupPath(cue.ParsePath("secrets"))
	if !secretsVal.Exists() {
		return nil
	}

	iter, err := secretsVal.Fields(cue.Optional(true))
	if err != nil {
		return err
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
		return nil
	}

	recOpts := secrets.DefaultRecipientOptions(destDir, target, configRecipients)
	loadedRecs, err := secrets.LoadRecipients(recOpts)
	if err != nil {
		return err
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
				return promptErr
			}
			create = strings.EqualFold(ans, "y") || strings.EqualFold(ans, "yes")
		}

		if !create {
			_, _ = fmt.Fprintf(eng.Out, "Skipped secret encryption. To configure age recipients later, either:\n")
			_, _ = fmt.Fprintf(eng.Out, "  - Add a public key (.pub) under octocompose/recipients/<name>/\n")
			_, _ = fmt.Fprintf(eng.Out, "  - Add a public key (.pub) under %s/\n", recDir)
			_, _ = fmt.Fprintf(eng.Out, "  - Or set OCTOCOMPOSE_AGE_RECIPIENTS\n")
			return nil
		}

		if dryRun {
			_, _ = fmt.Fprintf(eng.Out, "dry-run: would generate age identity in %s and save public key to %s\n", idPath, recPath)
			return nil
		}

		rec, createdIDPath, createdRecPath, genErr := secrets.GenerateIdentity("", "default", false)
		if genErr != nil {
			return genErr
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
		return err
	}

	_, _ = fmt.Fprintf(eng.Out, "Encrypting secrets for %d recipient(s):\n", len(loadedRecs))
	for _, lr := range loadedRecs {
		_, _ = fmt.Fprintf(eng.Out, "  - %s (%s)\n", lr.Name, lr.Source)
		if !lr.InRepo {
			pinnedRel, pinErr := secrets.PinRecipient(destDir, lr)
			if pinErr != nil {
				return pinErr
			}
			_, _ = fmt.Fprintf(eng.Out, "  pinned recipient to %s\n", pinnedRel)
		}
	}

	recipients := secrets.Recipients(loadedRecs)

	for _, task := range tasks {
		dest := filepath.Join(destDir, "secrets", task.name+".age")
		if task.generate != "" {
			val, genErr := secrets.GenerateSecret(task.generate)
			if genErr != nil {
				return fmt.Errorf("generating secret %s: %w", task.name, genErr)
			}
			err = secrets.WriteEncryptedSecret(dest, []byte(val), recipients)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(eng.Out, "generated and encrypted secrets/%s.age (%s)\n", task.name, task.generate)
			continue
		}

		val, promptErr := eng.PromptLine(fmt.Sprintf("Enter %s (leave empty to skip)", task.promptMsg), "")
		if promptErr != nil {
			return promptErr
		}
		if val == "" {
			continue
		}
		err = secrets.WriteEncryptedSecret(dest, []byte(val), recipients)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(eng.Out, "encrypted secrets/%s.age\n", task.name)
	}

	return nil
}

func resolvePath(cwd string, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}

	return filepath.Clean(filepath.Join(cwd, p))
}

func parseTrailingVersion(dir string) (git.Version, bool) {
	cleaned := filepath.Clean(dir)
	revPart := filepath.Base(cleaned)
	semPart := filepath.Base(filepath.Dir(cleaned))
	ver, err := git.ParseVersion(semPart + "/" + revPart)
	if err != nil || ver.Revision < 1 {
		return git.Version{}, false
	}

	return ver, true
}

// findChartRepoRoot walks up from dir and returns the nearest directory holding
// cue.mod/module.cue, including the vendor module roots <dir>/octo and
// <dir>/.octo. Returns "" when no module root is found.
func findChartRepoRoot(dir string) string {
	cur := filepath.Clean(dir)
	for {
		_, err := os.Stat(filepath.Join(cur, shared.CueModDir, "module.cue")) //nolint:gosec // walking up from user cwd to locate module root
		if err == nil {
			return cur
		}
		for _, prefix := range git.ModuleRootPrefixes {
			_, err = os.Stat(filepath.Join(cur, filepath.FromSlash(prefix), shared.CueModDir, "module.cue")) //nolint:gosec // walking up from user cwd to locate module root
			if err == nil {
				return filepath.Join(cur, filepath.FromSlash(prefix))
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

func readCueModulePath(repoRoot string) string {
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

func sanitizeChartName(raw string) string {
	var out strings.Builder
	for _, r := range strings.ToLower(raw) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			out.WriteRune(r)
		}
	}
	if out.Len() == 0 {
		return "app"
	}

	return out.String()
}

func populateGitSigner(ctx context.Context, repoRoot string) {
	signingKey := gitConfigValue(ctx, repoRoot, "user.signingkey")
	if signingKey == "" {
		return
	}

	pubLine, err := resolveSigningPublicKey(signingKey)
	if err != nil {
		return
	}

	userName := sanitizeChartName(gitConfigValue(ctx, repoRoot, "user.name"))
	_ = trust.WriteSigner(filepath.Join(repoRoot, shared.SignersDir), userName+"/key1.pub", pubLine)
}

func gitConfigValue(ctx context.Context, dir string, key string) string {
	cmd := exec.CommandContext(ctx, "git", "config", "--get", key) //nolint:gosec // reads git config key
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(out))
}

func resolveSigningPublicKey(signingKey string) (string, error) {
	trimmed := strings.TrimSpace(signingKey)
	if trimmed == "" {
		return "", fmt.Errorf("git user.signingkey is not configured")
	}
	literal, ok := strings.CutPrefix(trimmed, "key::")
	if ok {
		return strings.TrimSpace(literal), nil
	}

	expanded := trimmed
	if strings.HasPrefix(expanded, "~/") {
		home, err := os.UserHomeDir()
		if err == nil {
			expanded = filepath.Join(home, expanded[2:])
		}
	}

	for _, candidate := range []string{expanded, expanded + ".pub"} {
		data, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		_, parseErr := trust.ParseSigner("key.pub", data)
		if parseErr == nil {
			return strings.TrimSpace(string(data)), nil
		}
	}

	return "", fmt.Errorf("cannot read SSH public key from user.signingkey %q", signingKey)
}

func selectInitExtensions(
	eng *octo.Engine,
	baseVal cue.Value,
	discovered []string,
	assumeYes bool,
) ([]string, error) {
	type extInfo struct {
		description string
		isDefault   bool
	}
	meta := make(map[string]extInfo, len(discovered))
	metaExts := baseVal.LookupPath(cue.MakePath(cue.Str("meta"), cue.Str("extensions")))
	if metaExts.Exists() {
		iter, err := metaExts.Fields(cue.Optional(true))
		if err == nil {
			for iter.Next() {
				name := iter.Selector().Unquoted()
				ev := iter.Value()
				var info extInfo
				d := ev.LookupPath(cue.MakePath(cue.Str("description")))
				if d.Exists() {
					info.description, _ = d.String()
				}
				def := ev.LookupPath(cue.MakePath(cue.Str("default")))
				if def.Exists() {
					info.isDefault, _ = def.Bool()
				}
				meta[name] = info
			}
		}
	}

	var defaults []string
	for _, name := range discovered {
		if meta[name].isDefault {
			defaults = append(defaults, name)
		}
	}

	if assumeYes {
		return defaults, nil
	}

	_, _ = fmt.Fprintf(eng.Out, "Available extensions:\n")
	for _, name := range discovered {
		info := meta[name]
		marker := ""
		if info.isDefault {
			marker = " (default)"
		}
		if info.description != "" {
			_, _ = fmt.Fprintf(eng.Out, "  - %s%s: %s\n", name, marker, info.description)
		} else {
			_, _ = fmt.Fprintf(eng.Out, "  - %s%s\n", name, marker)
		}
	}

	defaultPrompt := strings.Join(defaults, ",")
	ans, err := eng.PromptLine("Extensions to enable (comma-separated, or \"none\")", defaultPrompt)
	if err != nil {
		return nil, err
	}

	return parseExtensionSelection([]string{ans}, discovered)
}

func parseExtensionSelection(raw []string, discovered []string) ([]string, error) {
	avail := make(map[string]bool, len(discovered))
	for _, name := range discovered {
		avail[name] = true
	}

	var tokens []string
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			tokens = append(tokens, trimmed)
		}
	}
	if len(tokens) == 0 {
		return nil, nil
	}

	hasNone := false
	for _, tok := range tokens {
		if tok == "none" {
			hasNone = true
			break
		}
	}
	if hasNone {
		if len(tokens) > 1 {
			return nil, fmt.Errorf("cannot combine \"none\" with other extensions")
		}
		return nil, nil
	}

	seen := make(map[string]bool, len(tokens))
	var selected []string
	for _, tok := range tokens {
		if !avail[tok] {
			return nil, fmt.Errorf("%w %q (available: %s)", render.ErrUnknownExtension, tok, strings.Join(discovered, ", "))
		}
		if seen[tok] {
			continue
		}
		seen[tok] = true
		selected = append(selected, tok)
	}

	return selected, nil
}

func validateChartDir(dir string) error {
	cueCtx := cuecontext.New()
	baseVal, err := render.LoadChartDir(cueCtx, dir, "", nil)
	if err != nil {
		return err
	}
	err = baseVal.Validate()
	if err != nil {
		return err
	}

	discovered, err := render.DiscoverExtensions(dir)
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
				return fmt.Errorf("meta.extensions references %w %q in %s", render.ErrUnknownExtension, extName, dir)
			}
		}
	}

	for _, ext := range discovered {
		extVal, loadErr := render.LoadChartDir(cueCtx, dir, "", []string{ext})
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

var errAlreadyPublished = errors.New("chart version already exists on remote")
