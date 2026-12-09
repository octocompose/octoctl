package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/trust"
)

func pullCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:     "pull",
		Category: "Deployment",
		Usage:    "Fetch chart sources, verify SSH-signed commits, and advance octocompose/sources pins (or sync any repo via --repo)",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "cache-dir",
				Usage: "Override local Git chart cache directory",
			},
			&cli.StringFlag{
				Name:  "repo",
				Usage: "Chart repository (<host>/<owner>/<repo>): only this pinned source, or the repo to pull standalone",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			repoFilter := strings.TrimSpace(cmd.String("repo"))

			pins, err := git.ListSourcePins(eng.Cwd)
			if err != nil {
				return err
			}

			cacheDir, err := resolveCacheDir(cmd)
			if err != nil {
				return err
			}
			globalCfg, err := config.LoadGlobal(eng.GlobalConfigPath)
			if err != nil {
				return err
			}

			if len(pins) == 0 {
				if repoFilter == "" {
					return fmt.Errorf("no chart sources pinned under octocompose/sources/; pass --repo <host>/<owner>/<repo> to pull an arbitrary chart repository")
				}

				branch, headRev, verified, signerCount, syncErr := syncVerifyRemote(ctx, cacheDir, repoFilter, globalCfg.Repos.Rewrite)
				if syncErr != nil {
					return syncErr
				}

				_, err = fmt.Fprintf(eng.Out, "%s: pulled into cache at %s (%s), verified, signed by %s %s, %d trusted signer(s)\n",
					repoFilter, shortRev(headRev), branch, verified.SignerName, verified.Fingerprint, signerCount)
				return err
			}

			repos := sortedPinRepos(pins, repoFilter)
			if repos == nil {
				return fmt.Errorf("%w: no source pinned for %s", git.ErrNotFound, repoFilter)
			}

			for _, repo := range repos {
				err = pullSource(ctx, eng, cacheDir, repo, pins[repo], globalCfg.Repos.Rewrite)
				if err != nil {
					return err
				}
			}

			return nil
		},
	}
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
		return "", "", trust.VerifiedCommit{}, 0, fmt.Errorf("verifying %s@%s: %w", repo, shortRev(headRev), err)
	}

	return branch, headRev, verified, len(signers), nil
}

func pullSource(ctx context.Context, eng *octo.Engine, cacheDir string, repo string, pin git.SourcePin, repoRewrites map[string]string) error {
	signersDir := trust.SignersDir(eng.Cwd, repo)
	trusted, err := trust.LoadSigners(signersDir)
	if err != nil {
		return err
	}
	if len(trusted) == 0 {
		return fmt.Errorf("%w for %s (run `octoctl octo trust` first)", trust.ErrNoSigners, repo)
	}

	cloneURL := pin.URL
	if cloneURL == "" || config.RewriteRepo(repo, repoRewrites) != repo {
		cloneURL = git.ResolveCloneURL(repo, repoRewrites)
	}
	repoDir, branch, newRev, err := git.Sync(ctx, cacheDir, repo, cloneURL, pin.Branch)
	if err != nil {
		return err
	}

	modPrefix, err := git.DetectModuleRoot(ctx, repoDir, newRev)
	if err != nil {
		return fmt.Errorf("detecting module root in %s: %w", repo, err)
	}

	verified, _, err := trust.VerifyChain(ctx, repoDir, pin.Revision, newRev, trusted, modPrefix)
	if err != nil {
		return fmt.Errorf("verifying %s %s..%s: %w", repo, shortRev(pin.Revision), shortRev(newRev), err)
	}

	newSignersHash, signersSynced, err := syncSignersOnHashChange(ctx, repoDir, newRev, signersDir, pin.SignersHash, modPrefix)
	if err != nil {
		return fmt.Errorf("syncing signers for %s@%s: %w", repo, shortRev(newRev), err)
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
		_, err = fmt.Fprintf(eng.Out, "%s: up to date at %s (signed by %s %s%s)\n", repo, shortRev(newRev), verified.SignerName, verified.Fingerprint, syncNote)
		return err
	}

	_, err = fmt.Fprintf(eng.Out, "%s: pulled %s -> %s (verified, signed by %s %s%s)\n", repo, shortRev(pin.Revision), shortRev(newRev), verified.SignerName, verified.Fingerprint, syncNote)
	return err
}

func syncSignersOnHashChange(ctx context.Context, repoDir string, rev string, signersDir string, oldHash string, modPrefix string) (string, bool, error) {
	newHash, err := git.TreeHash(ctx, repoDir, rev, git.PrefixPath(modPrefix, "signers"))
	if err != nil {
		return "", false, err
	}
	if newHash == oldHash {
		return newHash, false, nil
	}

	treeSigners, err := trust.LoadSignersFromGitTree(ctx, repoDir, rev, modPrefix)
	if err != nil {
		return "", false, err
	}
	err = trust.ReplaceSigners(signersDir, treeSigners)
	if err != nil {
		return "", false, err
	}

	return newHash, true, nil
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

func resolveCacheDir(cmd *cli.Command) (string, error) {
	cacheDir := cmd.String("cache-dir")
	if cacheDir == "" {
		cacheDir = strings.TrimSpace(os.Getenv("OCTOCOMPOSE_CACHE_DIR"))
	}
	if cacheDir == "" {
		var err error
		cacheDir, err = git.DefaultCacheDir()
		if err != nil {
			return "", err
		}
	}

	return cacheDir, nil
}

func shortRev(rev string) string {
	if len(rev) > 12 {
		return rev[:12]
	}

	return rev
}
