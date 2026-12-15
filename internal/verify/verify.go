// Package verify runs the chart trust and validation flows: pinned and
// standalone repository verification, local module vetting, and source pulling.
package verify

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/octocompose/octo/progress"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/trust"
)

// Options carries what the verify command reads.
type Options struct {
	RepoFilter string
	CacheDir   string
}

// PullOptions carries what the pull command reads.
type PullOptions struct {
	RepoFilter string
	CacheDir   string
}

// Pinned verifies every pinned chart source in eng.Cwd (or the one selected by
// opts.RepoFilter); with no pins at all it verifies opts.RepoFilter standalone.
func Pinned(ctx context.Context, eng *octo.Engine, opts Options) error {
	pins, err := git.ListSourcePins(eng.Cwd)
	if err != nil {
		return err
	}

	if len(pins) == 0 {
		if opts.RepoFilter == "" {
			return fmt.Errorf("no chart sources pinned under octocompose/sources/; pass --repo <host>/<owner>/<repo> to verify an arbitrary chart repository")
		}

		globalCfg, err := config.LoadGlobal(eng.GlobalConfigPath)
		if err != nil {
			return err
		}

		return RemoteRepo(ctx, eng, opts.CacheDir, opts.RepoFilter, globalCfg.Repos.Rewrite)
	}

	repos := sortedPinRepos(pins, opts.RepoFilter)
	if repos == nil {
		return fmt.Errorf("%w: no source pinned for %s", git.ErrNotFound, opts.RepoFilter)
	}

	prog := eng.Progress
	if prog == nil {
		prog = progress.Quiet(eng.Err)
	}
	prog.Start(ctx, "verify")
	verifyOK := false
	defer func() {
		prog.Done(verifyOK)
	}()

	for _, repo := range repos {
		prog.On(progress.Event{ID: repo, Text: "Verifying", Status: progress.Working})
		err = source(ctx, eng, opts.CacheDir, repo, pins[repo])
		if err != nil {
			prog.On(progress.Event{ID: repo, Text: "Failed", Status: progress.Error})
			return err
		}
		prog.On(progress.Event{ID: repo, Text: "Verified", Status: progress.Done})
	}

	verifyOK = true
	return nil
}

// LocalDir vets a local chart module on the working tree: module-wide CUE vet
// plus render.ValidateChartDir on every apps/<name>/v*/r*/ dir and validation
// of every package under packages/. No git or trust checks -
// local uncommitted work has no signatures yet.
func LocalDir(eng *octo.Engine, dir string) error {
	prog := eng.Progress
	if prog == nil {
		prog = progress.Quiet(eng.Err)
	}
	prog.Start(context.Background(), "verify")
	verifyOK := false
	defer func() {
		prog.Done(verifyOK)
	}()

	moduleRoot := git.FindChartRepoRoot(dir)
	if moduleRoot == "" {
		return fmt.Errorf("no cue.mod/module.cue found above %s", dir)
	}

	prog.On(progress.Event{ID: "module", Text: "Vetting CUE module", Status: progress.Working})
	err := render.VetModule(moduleRoot)
	if err != nil {
		prog.On(progress.Event{ID: "module", Text: "Failed", Status: progress.Error})
		return fmt.Errorf("vetting module %s: %w", moduleRoot, err)
	}
	prog.On(progress.Event{ID: "module", Text: "Clean", Status: progress.Done})

	versionDirs, err := git.ChartVersionDirs(moduleRoot)
	if err != nil {
		return err
	}
	for i, verDir := range versionDirs {
		rel, relErr := filepath.Rel(moduleRoot, verDir)
		if relErr != nil {
			rel = verDir
		}
		relSlash := filepath.ToSlash(rel)
		prog.On(progress.Event{ID: "charts", Text: relSlash, Status: progress.Working, Current: int64(i), Total: int64(len(versionDirs))})
		err = render.ValidateChartDir(verDir, eng.RuntimeExtensions)
		if err != nil {
			prog.On(progress.Event{ID: "charts", Text: relSlash + " failed", Status: progress.Error})
			return fmt.Errorf("chart version %s: %w", relSlash, err)
		}
	}
	if len(versionDirs) > 0 {
		prog.On(progress.Event{ID: "charts", Text: fmt.Sprintf("%d valid", len(versionDirs)), Status: progress.Done, Current: int64(len(versionDirs)), Total: int64(len(versionDirs))})
	}

	prog.On(progress.Event{ID: "packages", Text: "Validating packages", Status: progress.Working})
	libVersions, err := render.ValidatePackages(moduleRoot, eng.RuntimeExtensions)
	if err != nil {
		prog.On(progress.Event{ID: "packages", Text: "Failed", Status: progress.Error})
		return err
	}
	prog.On(progress.Event{ID: "packages", Text: fmt.Sprintf("%d valid", libVersions), Status: progress.Done})

	verifyOK = true
	prog.Done(true)
	_, err = fmt.Fprintf(eng.Out, "%s: module vets clean, %d chart versions valid, %d package versions valid\n", dir, len(versionDirs), libVersions)
	return err
}

// RemoteRepo syncs an arbitrary chart repo into the cache (all refs, with tags) and
// verifies every commit reachable from every ref against the signer set active at that
// commit, then CUE-validates every chart version at the default-branch tip.
func RemoteRepo(ctx context.Context, eng *octo.Engine, cacheDir string, repo string, repoRewrites map[string]string) error {
	cloneURL := git.ResolveCloneURL(repo, repoRewrites)
	repoDir, branch, headRev, err := git.SyncWithTags(ctx, cacheDir, repo, cloneURL, "")
	if err != nil {
		return fmt.Errorf("syncing %s from %s (check the repo exists and repos.rewrite mirrors): %w", repo, cloneURL, err)
	}

	modPrefix, err := git.DetectModuleRoot(ctx, repoDir, headRev)
	if err != nil {
		return fmt.Errorf("detecting module root in %s: %w", repo, err)
	}

	res, err := trust.VerifyRepoAll(ctx, repoDir, modPrefix)
	if err != nil {
		return fmt.Errorf("verifying %s whole repo: %w", repo, err)
	}

	tipSigners, err := trust.LoadSignersFromGitTree(ctx, repoDir, headRev, modPrefix)
	if err != nil {
		return err
	}
	verified, err := trust.VerifyCommit(ctx, repoDir, headRev, tipSigners, modPrefix)
	if err != nil {
		return fmt.Errorf("verifying %s@%s: %w", repo, git.ShortRev(headRev), err)
	}
	activeSigners := 0
	for _, s := range tipSigners {
		if !s.Revoked() {
			activeSigners++
		}
	}

	_, err = fmt.Fprintf(eng.Out, "%s: %d commits across %d refs verified, %d active signer(s), tip %s (%s) signed by %s %s\n",
		repo, res.Commits, res.Refs, activeSigners, git.ShortRev(headRev), branch, verified.SignerName, verified.Fingerprint)
	if err != nil {
		return err
	}

	versionDirs, err := chartVersionDirsAt(ctx, repoDir, headRev, modPrefix)
	if err != nil {
		return err
	}
	if len(versionDirs) > 0 {
		err = git.Checkout(ctx, repoDir, headRev, versionDirs...)
		if err != nil {
			return err
		}
		for _, dir := range versionDirs {
			err = render.ValidateChartDir(filepath.Join(repoDir, filepath.FromSlash(dir)), eng.RuntimeExtensions)
			if err != nil {
				return fmt.Errorf("chart version %s at %s: %w", dir, git.ShortRev(headRev), err)
			}
		}
	} else {
		// The default sparse set (which includes packages/) still has
		// to be on disk for the library walk below.
		err = git.Checkout(ctx, repoDir, headRev)
		if err != nil {
			return err
		}
	}

	_, err = fmt.Fprintf(eng.Out, "%d chart versions valid at %s\n", len(versionDirs), git.ShortRev(headRev))
	if err != nil {
		return err
	}

	libVersions, err := render.ValidatePackages(filepath.Join(repoDir, filepath.FromSlash(modPrefix)), eng.RuntimeExtensions)
	if err != nil {
		return fmt.Errorf("validating packages at %s: %w", git.ShortRev(headRev), err)
	}

	_, err = fmt.Fprintf(eng.Out, "%d package versions valid at %s\n", libVersions, git.ShortRev(headRev))
	if err != nil {
		return err
	}

	// Whole-module vet at the tip: packages/, and
	// cross-package imports are not covered by the per-version checks above. The cache clone
	// is sparse, so materialize the full tree first.
	err = git.CheckoutFull(ctx, repoDir, headRev)
	if err != nil {
		return fmt.Errorf("checking out full module at %s: %w", git.ShortRev(headRev), err)
	}
	moduleRoot := filepath.Join(repoDir, filepath.FromSlash(modPrefix))
	err = render.VetModule(moduleRoot)
	if err != nil {
		return fmt.Errorf("vetting module at %s: %w", git.ShortRev(headRev), err)
	}

	_, err = fmt.Fprintf(eng.Out, "module vets clean at %s\n", git.ShortRev(headRev))
	return err
}

// chartVersionDirsAt lists every <semver>/r<N> chart version dir under apps/ at rev,
// both at the git root and under the module-root prefix.
func chartVersionDirsAt(ctx context.Context, repoDir string, rev string, modPrefix string) ([]string, error) {
	prefixes := []string{""}
	if modPrefix != "" {
		prefixes = append(prefixes, modPrefix)
	}

	var dirs []string
	for _, prefix := range prefixes {
		appsPath := git.PrefixPath(prefix, shared.AppsDir)
		apps, err := git.ListTreeDirs(ctx, repoDir, rev, appsPath)
		if err != nil {
			return nil, fmt.Errorf("listing apps at %s: %w", git.ShortRev(rev), err)
		}
		for _, app := range apps {
			appPath := git.PrefixPath(prefix, shared.AppsDir+"/"+app)
			versions, err := git.DiscoverVersionsAt(ctx, repoDir, rev, appPath)
			if err != nil {
				return nil, err
			}
			for _, v := range versions {
				dirs = append(dirs, appPath+"/"+v.String())
			}
		}
	}

	return dirs, nil
}

func source(ctx context.Context, eng *octo.Engine, cacheDir string, repo string, pin git.SourcePin) error {
	trusted, err := trust.LoadSigners(trust.SignersDir(eng.Cwd, repo))
	if err != nil {
		return err
	}
	if len(trusted) == 0 {
		return fmt.Errorf("%w for %s (run `octoctl octo trust` first)", trust.ErrNoSigners, repo)
	}

	repoDir := git.RepoCacheDir(cacheDir, repo)
	if !git.HasCommit(ctx, repoDir, pin.Revision) {
		return fmt.Errorf("%w: %s@%s not in cache %s (run `octoctl octo pull` first)", git.ErrNotFound, repo, git.ShortRev(pin.Revision), repoDir)
	}

	modPrefix, err := git.DetectModuleRoot(ctx, repoDir, pin.Revision)
	if err != nil {
		return fmt.Errorf("detecting module root in %s: %w", repo, err)
	}

	verified, err := trust.VerifyCommit(ctx, repoDir, pin.Revision, trusted, modPrefix)
	if err != nil {
		return fmt.Errorf("verifying %s@%s: %w", repo, git.ShortRev(pin.Revision), err)
	}

	_, err = fmt.Fprintf(eng.Out, "%s: %s verified (signed by %s %s)\n", repo, git.ShortRev(pin.Revision), verified.SignerName, verified.Fingerprint)
	if err != nil {
		return err
	}

	versions, err := git.ListTargetVersions(eng.Cwd, repo)
	if err != nil {
		return err
	}

	for _, tv := range versions {
		versionedPath := tv.Subpath + "/" + tv.Version.String()
		ok, err := git.PathExistsAt(ctx, repoDir, pin.Revision, versionedPath)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s %s pinned for %s does not exist at %s", git.ErrNotFound, repo, versionedPath, tv.Target, git.ShortRev(pin.Revision))
		}

		_, err = fmt.Fprintf(eng.Out, "  %s: %s present at %s\n", tv.Target, versionedPath, git.ShortRev(pin.Revision))
		if err != nil {
			return err
		}
	}

	return nil
}

func sortedPinRepos(pins map[string]git.SourcePin, only string) []string {
	repos := make([]string, 0, len(pins))
	for repo := range pins {
		repos = append(repos, repo)
	}
	slices.Sort(repos)

	if only != "" {
		_, ok := pins[only]
		if !ok {
			return nil
		}
		return []string{only}
	}

	return repos
}
