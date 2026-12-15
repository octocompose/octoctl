package verify

import (
	"context"
	"fmt"

	"github.com/octocompose/octo/progress"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/trust"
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

	pins, err := git.ListSourcePins(eng.Cwd)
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
		branch, headRev, verified, signerCount, syncErr := syncVerifyRemote(ctx, opts.CacheDir, opts.RepoFilter, globalCfg.Repos.Rewrite)
		if syncErr != nil {
			prog.On(progress.Event{ID: opts.RepoFilter, Text: "Failed", Status: progress.Error})
			return syncErr
		}
		prog.On(progress.Event{ID: opts.RepoFilter, Text: "Verified", Status: progress.Done})
		pullOK = true
		prog.Done(true)

		_, err = fmt.Fprintf(eng.Out, "%s: pulled into cache at %s (%s), verified, signed by %s %s, %d trusted signer(s)\n",
			opts.RepoFilter, git.ShortRev(headRev), branch, verified.SignerName, verified.Fingerprint, signerCount)
		return err
	}

	repos := sortedPinRepos(pins, opts.RepoFilter)
	if repos == nil {
		return fmt.Errorf("%w: no source pinned for %s", git.ErrNotFound, opts.RepoFilter)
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

// syncVerifyRemote syncs repo into the cache and verifies its branch HEAD against the
// repo's own root signers/ (self-anchored chain of trust).
func syncVerifyRemote(ctx context.Context, cacheDir string, repo string, repoRewrites map[string]string) (string, string, trust.VerifiedCommit, int, error) {
	cloneURL := git.ResolveCloneURL(repo, repoRewrites)
	repoDir, branch, headRev, err := git.Sync(ctx, cacheDir, repo, cloneURL, "")
	if err != nil {
		return "", "", trust.VerifiedCommit{}, 0, fmt.Errorf("pulling %s from %s (check the repo exists and repos.rewrite mirrors): %w", repo, cloneURL, err)
	}

	modPrefix, err := git.DetectModuleRoot(ctx, repoDir, headRev)
	if err != nil {
		return "", "", trust.VerifiedCommit{}, 0, fmt.Errorf("detecting module root in %s: %w", repo, err)
	}

	verified, signers, err := trust.VerifyRepoAt(ctx, repoDir, headRev, modPrefix)
	if err != nil {
		return "", "", trust.VerifiedCommit{}, 0, fmt.Errorf("verifying %s@%s: %w", repo, git.ShortRev(headRev), err)
	}

	return branch, headRev, verified, len(signers), nil
}

func pullSource(ctx context.Context, eng *octo.Engine, prog progress.Processor, cacheDir string, repo string, pin git.SourcePin, repoRewrites map[string]string) error {
	prog.On(progress.Event{ID: repo, Text: "Syncing", Status: progress.Working})
	signersDir := trust.SignersDir(eng.Cwd, repo)
	trusted, err := trust.LoadSigners(signersDir)
	if err != nil {
		prog.On(progress.Event{ID: repo, Text: "Failed", Status: progress.Error})
		return err
	}
	if len(trusted) == 0 {
		prog.On(progress.Event{ID: repo, Text: "No trusted signers", Status: progress.Error})
		return fmt.Errorf("%w for %s (run `octoctl octo trust` first)", trust.ErrNoSigners, repo)
	}

	cloneURL := pin.URL
	if cloneURL == "" || config.RewriteRepo(repo, repoRewrites) != repo {
		cloneURL = git.ResolveCloneURL(repo, repoRewrites)
	}
	repoDir, branch, newRev, err := git.Sync(ctx, cacheDir, repo, cloneURL, pin.Branch)
	if err != nil {
		prog.On(progress.Event{ID: repo, Text: "Sync failed", Status: progress.Error})
		return err
	}

	modPrefix, err := git.DetectModuleRoot(ctx, repoDir, newRev)
	if err != nil {
		prog.On(progress.Event{ID: repo, Text: "Module root failed", Status: progress.Error})
		return fmt.Errorf("detecting module root in %s: %w", repo, err)
	}

	prog.On(progress.Event{ID: repo, Text: "Verifying signatures", Status: progress.Working})
	verified, _, err := trust.VerifyChain(ctx, repoDir, pin.Revision, newRev, trusted, modPrefix)
	if err != nil {
		prog.On(progress.Event{ID: repo, Text: "Verification failed", Status: progress.Error})
		return fmt.Errorf("verifying %s %s..%s: %w", repo, git.ShortRev(pin.Revision), git.ShortRev(newRev), err)
	}

	newSignersHash, signersSynced, err := trust.SyncSignersOnHashChange(ctx, repoDir, newRev, signersDir, pin.SignersHash, modPrefix)
	if err != nil {
		return fmt.Errorf("syncing signers for %s@%s: %w", repo, git.ShortRev(newRev), err)
	}

	if newRev != pin.Revision || signersSynced {
		err = git.WriteSourcePin(eng.Cwd, repo, git.SourcePin{
			URL:         pin.URL,
			Branch:      branch,
			Revision:    newRev,
			SignersHash: newSignersHash,
			Aliases:     pin.Aliases,
		})
		if err != nil {
			return err
		}
	}

	syncNote := ""
	if signersSynced {
		syncNote = ", signers synced"
	}

	if newRev == pin.Revision {
		prog.On(progress.Event{ID: repo, Text: "Up to date", Status: progress.Done})
		_, err = fmt.Fprintf(eng.Out, "%s: up to date at %s (signed by %s %s%s)\n", repo, git.ShortRev(newRev), verified.SignerName, verified.Fingerprint, syncNote)
		return err
	}

	prog.On(progress.Event{ID: repo, Text: "Pulled", Status: progress.Done})
	_, err = fmt.Fprintf(eng.Out, "%s: pulled %s -> %s (verified, signed by %s %s%s)\n", repo, git.ShortRev(pin.Revision), git.ShortRev(newRev), verified.SignerName, verified.Fingerprint, syncNote)
	return err
}
