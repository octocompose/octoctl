package verify

import (
	"context"
	"fmt"
	"path"

	"github.com/octocompose/octoctl/internal/shared"

	octogit "github.com/octocompose/octo/git"
	"github.com/octocompose/octo/progress"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/octo"
)

// Pull fetches every pinned chart source in eng.Cwd (or opts.RepoFilter
// standalone), verifies the signed commit chain, and advances the source pins.
func Pull(ctx context.Context, eng *octo.Engine, opts PullOptions) error {
	prog := eng.Progress
	if prog == nil {
		prog = progress.Quiet(eng.Err)
	}
	prog.Start(ctx, "pull")
	pullOK := false
	defer func() {
		prog.Done(pullOK)
	}()

	pins, err := shared.ListSourcePins(eng.Cwd)
	if err != nil {
		return err
	}

	globalCfg, err := config.LoadGlobal(eng.GlobalConfigPath)
	if err != nil {
		return err
	}

	if len(pins) == 0 {
		if opts.RepoFilter == "" {
			return fmt.Errorf("no chart sources pinned under octocompose/sources/; pass --repo <host>/<owner>/<repo> to pull an arbitrary chart repository")
		}

		prog.On(progress.Event{ID: opts.RepoFilter, Text: "Syncing", Status: progress.Working})
		branch, headRev, res, syncErr := syncVerifyRemote(ctx, opts.CacheDir, opts.RepoFilter, globalCfg.Repos.Rewrite)
		if syncErr != nil {
			prog.On(progress.Event{ID: opts.RepoFilter, Text: "Failed", Status: progress.Error})
			return syncErr
		}
		prog.On(progress.Event{ID: opts.RepoFilter, Text: "Verified", Status: progress.Done})
		pullOK = true
		prog.Done(true)

		_, err = fmt.Fprintf(eng.Out, "%s: pulled into cache at %s (%s), verified, signed by %s/%s %s, %d key(s)\n",
			opts.RepoFilter, shared.ShortRev(headRev), branch, res.Commit.Role, res.Commit.UUID, res.Commit.Fingerprint, len(res.Keys))
		return err
	}

	repos := sortedPinRepos(pins, opts.RepoFilter)
	if repos == nil {
		return fmt.Errorf("%w: no source pinned for %s", shared.ErrNotFound, opts.RepoFilter)
	}

	err = shared.VerifyDeployment(ctx, eng.Cwd)
	if err != nil {
		return err
	}

	for _, repo := range repos {
		err = pullSource(ctx, eng, prog, opts.CacheDir, repo, pins[repo], globalCfg.Repos.Rewrite)
		if err != nil {
			return err
		}
	}

	pullOK = true
	return nil
}

// syncVerifyRemote syncs repo into the cache and verifies its branch HEAD from
// genesis (self-anchored chain of trust, TOFU).
func syncVerifyRemote(ctx context.Context, cacheDir string, repo string, repoRewrites map[string]string) (string, string, octogit.Result, error) {
	cloneURL := shared.ResolveCloneURL(repo, repoRewrites)
	repoDir, branch, headRev, err := octogit.Sync(ctx, cacheDir, repo, cloneURL, "")
	if err != nil {
		return "", "", octogit.Result{}, fmt.Errorf("pulling %s from %s (check the repo exists and repos.rewrite mirrors): %w", repo, cloneURL, err)
	}

	modPrefix, err := shared.DetectModuleRoot(ctx, repoDir, headRev)
	if err != nil {
		return "", "", octogit.Result{}, fmt.Errorf("detecting module root in %s: %w", repo, err)
	}

	cfg := octogit.Config{Dir: repoDir, Prefix: modPrefix}
	res, err := octogit.Verify(ctx, cfg, "", headRev)
	if err != nil {
		return "", "", octogit.Result{}, fmt.Errorf("verifying %s@%s: %w", repo, shared.ShortRev(headRev), err)
	}

	return branch, headRev, res, nil
}

func pullSource(ctx context.Context, eng *octo.Engine, prog progress.Processor, cacheDir string, repo string, pin shared.SourcePin, repoRewrites map[string]string) error {
	prog.On(progress.Event{ID: repo, Text: "Syncing", Status: progress.Working})

	cloneURL := pin.URL
	if cloneURL == "" || shared.RewriteRepo(repo, repoRewrites) != repo {
		cloneURL = shared.ResolveCloneURL(repo, repoRewrites)
	}
	repoDir, branch, newRev, err := octogit.Sync(ctx, cacheDir, repo, cloneURL, pin.Branch)
	if err != nil {
		prog.On(progress.Event{ID: repo, Text: "Sync failed", Status: progress.Error})
		return err
	}

	modPrefix, err := shared.DetectModuleRoot(ctx, repoDir, newRev)
	if err != nil {
		prog.On(progress.Event{ID: repo, Text: "Module root failed", Status: progress.Error})
		return fmt.Errorf("detecting module root in %s: %w", repo, err)
	}

	prog.On(progress.Event{ID: repo, Text: "Verifying signatures", Status: progress.Working})
	cfg := octogit.Config{Dir: repoDir, Prefix: modPrefix, Pin: pin.SignersHash}
	res, err := octogit.Verify(ctx, cfg, pin.Revision, newRev)
	if err != nil {
		prog.On(progress.Event{ID: repo, Text: "Verification failed", Status: progress.Error})
		return fmt.Errorf("verifying %s %s..%s: %w", repo, shared.ShortRev(pin.Revision), shared.ShortRev(newRev), err)
	}

	if res.Commit.SHA != pin.Revision || res.Pin != pin.SignersHash {
		err = shared.WriteSourcePin(eng.Cwd, repo, shared.SourcePin{
			URL:         pin.URL,
			Branch:      branch,
			Revision:    res.Commit.SHA,
			SignersHash: res.Pin,
			Aliases:     pin.Aliases,
		})
		if err != nil {
			return err
		}
		_, err = shared.CommitDeployment(ctx, eng.Cwd, "pull: update "+repo+" to "+shared.ShortRev(res.Commit.SHA),
			path.Join(shared.DeploymentDir, shared.SourcesDir, repo))
		if err != nil {
			return err
		}
	}

	signer := res.Commit.Role + "/" + res.Commit.UUID

	if res.Commit.SHA == pin.Revision {
		prog.On(progress.Event{ID: repo, Text: "Up to date", Status: progress.Done})
		_, err = fmt.Fprintf(eng.Out, "%s: up to date at %s (signed by %s %s)\n", repo, shared.ShortRev(res.Commit.SHA), signer, res.Commit.Fingerprint)
		return err
	}

	prog.On(progress.Event{ID: repo, Text: "Pulled", Status: progress.Done})
	_, err = fmt.Fprintf(eng.Out, "%s: pulled %s -> %s (verified, signed by %s %s)\n", repo, shared.ShortRev(pin.Revision), shared.ShortRev(res.Commit.SHA), signer, res.Commit.Fingerprint)
	return err
}
