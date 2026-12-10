package publish

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"golang.org/x/mod/semver"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/registry"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/shared"
)

// VersionOptions carries what the chart version command reads.
type VersionOptions struct {
	FromDir string
	NewVer  string
	Force   bool
	DryRun  bool
}

// ChartVersion drives `octo chart version`. With an explicit new-ver arg it
// behaves exactly like before; without one it gathers findings (open PRs for
// the app, local changes under the app dir, upstream image tag), prints them,
// and prompts for the new version and revision (defaults when stdin is piped).
func ChartVersion(ctx context.Context, eng *octo.Engine, opts VersionOptions) error {
	oldVer, ok := git.ParseTrailingVersion(opts.FromDir)
	if !ok {
		return fmt.Errorf("%w: source directory %s must end in <semver>/r<N>", git.ErrInvalidVersion, opts.FromDir)
	}

	if opts.NewVer != "" {
		newVer, destDir, err := parseNewVersionArg(opts.FromDir, oldVer, opts.NewVer)
		if err != nil {
			return err
		}
		return createChartVersion(eng, opts.FromDir, newVer, destDir, opts.Force, opts.DryRun)
	}

	findings := gatherVersionFindings(ctx, opts.FromDir)
	printVersionFindings(eng, findings)

	newVer := findings.defaultVersion(oldVer)
	if eng.Interactive() {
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

	destDir := chartVersionDestDir(opts.FromDir, newVer)
	return createChartVersion(eng, opts.FromDir, newVer, destDir, opts.Force, opts.DryRun)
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

	repoRoot := git.FindChartRepoRoot(fromDir)
	if repoRoot == "" {
		return f
	}
	gitRoot, err := git.ShowToplevel(ctx, repoRoot)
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
		base = git.ResolveMergeBaseBranch(ctx, gitRoot, "origin", "", "")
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
		_, _ = fmt.Fprintf(eng.Out, "local changes under %s: %s\n", f.appPrefix, strings.Join(f.changes, ","))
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

// createChartVersion copies fromDir to destDir as newVer, rewriting appVersion
// when the semver changed, and validates the copy.
func createChartVersion(eng *octo.Engine, fromDir string, newVer git.Version, destDir string, force bool, dryRun bool) error {
	oldVer, ok := git.ParseTrailingVersion(fromDir)
	if !ok {
		return fmt.Errorf("%w: source directory %s must end in <semver>/r<N>", git.ErrInvalidVersion, fromDir)
	}

	err := shared.PrepareInitDir(eng.Out, eng.Cwd, destDir, force, dryRun)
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

	err = render.ValidateChartDir(destDir)
	if err != nil {
		return fmt.Errorf("validating new version %s: %w", destDir, err)
	}

	_, err = fmt.Fprintf(eng.Out, "created chart version %s at %s\n", newVer.String(), destDir)
	return err
}
