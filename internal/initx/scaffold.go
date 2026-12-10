package initx

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/trust"
)

// VendorModule scaffolds the octo/ module root inside a vendor repository:
// octo/{cue.mod,signers} plus a first chart at octo/v1.0.0/r1. The module path
// defaults to <origin host>/<owner>/<repo>/octo derived from the repo's origin
// remote. Only the octo/ subdirectory is touched, never the vendor's own tree.
func VendorModule(ctx context.Context, eng *octo.Engine, dir string, module string, moduleSet bool, force bool, dryRun bool) error {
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
		host, ownerRepo := git.ParseRepoFromURL(strings.TrimSpace(string(urlOut)))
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

	return Chart(ctx, eng, filepath.Join(octoDir, "v1.0.0", "r1"), module, false, false)
}

// ChartsRepo scaffolds a charts monorepo root in dir.
func ChartsRepo(ctx context.Context, eng *octo.Engine, dir string, module string, force bool, dryRun bool) error {
	err := shared.PrepareInitDir(eng.Out, eng.Cwd, dir, force, dryRun)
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

// Chart scaffolds a new chart version directory at dir.
func Chart(ctx context.Context, eng *octo.Engine, dir string, module string, force bool, dryRun bool) error {
	ver, hasVer := git.ParseTrailingVersion(dir)
	if !hasVer {
		return fmt.Errorf("%w: chart directory %s must end in <semver>/r<N> (e.g. apps/myapp/v0.1.0/r1)", git.ErrInvalidVersion, dir)
	}

	err := shared.PrepareInitDir(eng.Out, eng.Cwd, dir, force, dryRun)
	if err != nil {
		return err
	}

	appDir := filepath.Dir(filepath.Dir(dir))
	repoRoot := git.FindChartRepoRoot(dir)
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

	maintainer := git.ConfigValue(ctx, "", "user.name")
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
	repoMod := render.ReadCueModulePath(repoRoot)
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

	err = render.ValidateChartExamples(ctx, eng.Out, dir, chartRef+"@"+ver.String())
	if err != nil {
		return fmt.Errorf("validating scaffolded chart: %w", err)
	}

	_, err = fmt.Fprintf(eng.Out, "initialized chart %s (%s) in %s\n", chartName, ver.String(), dir)
	return err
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
	signingKey := git.ConfigValue(ctx, repoRoot, "user.signingkey")
	if signingKey == "" {
		return
	}

	pubLine, err := trust.ResolveSigningPublicKey(signingKey)
	if err != nil {
		return
	}

	userName := sanitizeChartName(git.ConfigValue(ctx, repoRoot, "user.name"))
	_ = trust.WriteSigner(filepath.Join(repoRoot, shared.SignersDir), userName+"/key1.pub", pubLine)
}
