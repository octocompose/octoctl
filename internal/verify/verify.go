// Package verify runs the chart trust and validation flows: pinned and
// standalone repository verification, local module vetting, and source pulling.
package verify

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"

	octogit "github.com/octocompose/octo/git"
	"github.com/octocompose/octo/progress"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/shared"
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
	pins, err := shared.ListSourcePins(eng.Cwd)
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
		return fmt.Errorf("%w: no source pinned for %s", shared.ErrNotFound, opts.RepoFilter)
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

	moduleRoot := shared.FindChartRepoRoot(dir)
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

	versionDirs, err := shared.ChartVersionDirs(moduleRoot)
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

// RemoteRepo syncs an arbitrary chart repo into the cache (all refs, with tags),
// verifies every ref from genesis (matching the old VerifyRepoAll semantics),
// then CUE-validates every chart version at the default-branch tip.
func RemoteRepo(ctx context.Context, eng *octo.Engine, cacheDir string, repo string, repoRewrites map[string]string) error {
	cloneURL := shared.ResolveCloneURL(repo, repoRewrites)
	repoDir, branch, headRev, err := octogit.SyncWithTags(ctx, cacheDir, repo, cloneURL, "")
	if err != nil {
		return fmt.Errorf("syncing %s from %s (check the repo exists and repos.rewrite mirrors): %w", repo, cloneURL, err)
	}

	modPrefix, err := shared.DetectModuleRoot(ctx, repoDir, headRev)
	if err != nil {
		return fmt.Errorf("detecting module root in %s: %w", repo, err)
	}

	cfg := octogit.Config{Dir: repoDir, Prefix: modPrefix}

	// Verify every ref, not just the default branch tip.
	refs, err := octogit.ListRefs(ctx, repoDir)
	if err != nil {
		return fmt.Errorf("listing refs in %s: %w", repo, err)
	}

	var tipResult octogit.Result
	verifiedRefs := 0
	for _, ref := range refs {
		res, err := octogit.Verify(ctx, cfg, "", ref)
		if err != nil {
			return fmt.Errorf("verifying %s ref %s: %w", repo, ref, err)
		}
		verifiedRefs++
		if ref == "refs/heads/"+branch || ref == "refs/remotes/origin/"+branch {
			tipResult = res
		}
	}

	// If the default branch wasn't in the ref list, verify it explicitly.
	if tipResult.Commit.SHA == "" {
		res, err := octogit.Verify(ctx, cfg, "", headRev)
		if err != nil {
			return fmt.Errorf("verifying %s@%s: %w", repo, shared.ShortRev(headRev), err)
		}
		tipResult = res
		verifiedRefs++
	}

	activeKeys := tipResult.Keys.Active(tipResult.Commit.CommitterTime)

	_, err = fmt.Fprintf(eng.Out, "%s: %d refs verified, %d active key(s), tip %s (%s) signed by %s/%s %s\n",
		repo, verifiedRefs, len(activeKeys), shared.ShortRev(headRev), branch, tipResult.Commit.Role, tipResult.Commit.UUID, tipResult.Commit.Fingerprint)
	if err != nil {
		return err
	}

	versionDirs, err := chartVersionDirsAt(ctx, repoDir, headRev, modPrefix)
	if err != nil {
		return err
	}
	err = octogit.Checkout(ctx, repoDir, headRev)
	if err != nil {
		return err
	}
	for _, dir := range versionDirs {
		err = render.ValidateChartDir(filepath.Join(repoDir, filepath.FromSlash(dir)), eng.RuntimeExtensions)
		if err != nil {
			return fmt.Errorf("chart version %s at %s: %w", dir, shared.ShortRev(headRev), err)
		}
	}

	_, err = fmt.Fprintf(eng.Out, "%d chart versions valid at %s\n", len(versionDirs), shared.ShortRev(headRev))
	if err != nil {
		return err
	}

	libVersions, err := render.ValidatePackages(filepath.Join(repoDir, filepath.FromSlash(modPrefix)), eng.RuntimeExtensions)
	if err != nil {
		return fmt.Errorf("validating packages at %s: %w", shared.ShortRev(headRev), err)
	}

	_, err = fmt.Fprintf(eng.Out, "%d package versions valid at %s\n", libVersions, shared.ShortRev(headRev))
	if err != nil {
		return err
	}

	// Whole-module vet at the tip: cross-package imports are not covered by
	// the per-version checks above.
	moduleRoot := filepath.Join(repoDir, filepath.FromSlash(modPrefix))
	err = render.VetModule(moduleRoot)
	if err != nil {
		return fmt.Errorf("vetting module at %s: %w", shared.ShortRev(headRev), err)
	}

	_, err = fmt.Fprintf(eng.Out, "module vets clean at %s\n", shared.ShortRev(headRev))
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
		appsPath := shared.PrefixPath(prefix, shared.AppsDir)
		apps, err := octogit.ListDirs(ctx, repoDir, rev, appsPath)
		if err != nil {
			return nil, fmt.Errorf("listing apps at %s: %w", shared.ShortRev(rev), err)
		}
		for _, app := range apps {
			appPath := shared.PrefixPath(prefix, shared.AppsDir+"/"+app)
			versions, err := shared.DiscoverVersionsAt(ctx, repoDir, rev, appPath)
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

func source(ctx context.Context, eng *octo.Engine, cacheDir string, repo string, pin shared.SourcePin) error {
	repoDir := octogit.RepoCacheDir(cacheDir, repo)
	if !octogit.HasCommit(ctx, repoDir, pin.Revision) {
		return fmt.Errorf("%w: %s@%s not in cache %s (run `octoctl octo pull` first)", shared.ErrNotFound, repo, shared.ShortRev(pin.Revision), repoDir)
	}

	modPrefix, err := shared.DetectModuleRoot(ctx, repoDir, pin.Revision)
	if err != nil {
		return fmt.Errorf("detecting module root in %s: %w", repo, err)
	}

	// Full genesis walk, then compare the result against the stored pin.
	cfg := octogit.Config{Dir: repoDir, Prefix: modPrefix}
	res, err := octogit.Verify(ctx, cfg, "", pin.Revision)
	if err != nil {
		return fmt.Errorf("verifying %s@%s: %w", repo, shared.ShortRev(pin.Revision), err)
	}
	if res.Commit.SHA != pin.Revision || res.Pin != pin.SignersHash {
		return fmt.Errorf("pin mismatch for %s@%s: got (%s, %s), want (%s, %s)",
			repo, shared.ShortRev(pin.Revision), shared.ShortRev(res.Commit.SHA), res.Pin, shared.ShortRev(pin.Revision), pin.SignersHash)
	}

	_, err = fmt.Fprintf(eng.Out, "%s: %s verified (signed by %s/%s %s)\n", repo, shared.ShortRev(pin.Revision), res.Commit.Role, res.Commit.UUID, res.Commit.Fingerprint)
	if err != nil {
		return err
	}

	versions, err := shared.ListTargetVersions(eng.Cwd, repo)
	if err != nil {
		return err
	}

	for _, tv := range versions {
		versionedPath := tv.Subpath + "/" + tv.Version.String()
		ok, err := octogit.PathExists(ctx, repoDir, pin.Revision, versionedPath)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s %s pinned for %s does not exist at %s", shared.ErrNotFound, repo, versionedPath, tv.Target, shared.ShortRev(pin.Revision))
		}

		_, err = fmt.Fprintf(eng.Out, "  %s: %s present at %s\n", tv.Target, versionedPath, shared.ShortRev(pin.Revision))
		if err != nil {
			return err
		}
	}

	return nil
}

func sortedPinRepos(pins map[string]shared.SourcePin, only string) []string {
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
