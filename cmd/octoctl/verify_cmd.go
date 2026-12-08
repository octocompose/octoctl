package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/trust"
)

func verifyCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:     "verify",
		Category: "Deployment",
		Usage:    "Verify pinned chart sources, or an arbitrary chart repo (--repo) against its own root signers/",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "cache-dir",
				Usage: "Override local Git chart cache directory",
			},
			&cli.StringFlag{
				Name:  "repo",
				Usage: "Chart repository (<host>/<owner>/<repo>): only this pinned source, or the repo to verify standalone",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			repoFilter := strings.TrimSpace(cmd.String("repo"))

			pins, err := git.ListSourcePins(eng.Cwd)
			if err != nil {
				return err
			}

			if len(pins) == 0 {
				if repoFilter == "" {
					return fmt.Errorf("no chart sources pinned under octocompose/sources/; pass --repo <host>/<owner>/<repo> to verify an arbitrary chart repository")
				}

				cacheDir, err := resolveCacheDir(cmd)
				if err != nil {
					return err
				}
				globalCfg, err := config.LoadGlobal(eng.GlobalConfigPath)
				if err != nil {
					return err
				}

				return verifyRemoteRepo(ctx, eng, cacheDir, repoFilter, globalCfg.Repos.Rewrite)
			}

			repos := sortedPinRepos(pins, repoFilter)
			if repos == nil {
				return fmt.Errorf("%w: no source pinned for %s", git.ErrNotFound, repoFilter)
			}

			cacheDir, err := resolveCacheDir(cmd)
			if err != nil {
				return err
			}

			for _, repo := range repos {
				err = verifySource(ctx, eng, cacheDir, repo, pins[repo])
				if err != nil {
					return err
				}
			}

			return nil
		},
	}
}

// verifyRemoteRepo syncs an arbitrary chart repo into the cache and verifies its branch
// HEAD against the repo's own root signers/ (self-anchored chain of trust).
func verifyRemoteRepo(ctx context.Context, eng *octo.Engine, cacheDir string, repo string, repoRewrites map[string]string) error {
	branch, headRev, verified, signerCount, err := syncVerifyRemote(ctx, cacheDir, repo, repoRewrites)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(eng.Out, "%s: %s (%s) verified, signed by %s %s, %d trusted signer(s)\n",
		repo, shortRev(headRev), branch, verified.SignerName, verified.Fingerprint, signerCount)
	return err
}

func verifySource(ctx context.Context, eng *octo.Engine, cacheDir string, repo string, pin git.SourcePin) error {
	trusted, err := trust.LoadSigners(trust.SignersDir(eng.Cwd, repo))
	if err != nil {
		return err
	}
	if len(trusted) == 0 {
		return fmt.Errorf("%w for %s (run `octoctl octo trust` first)", trust.ErrNoSigners, repo)
	}

	repoDir := git.RepoCacheDir(cacheDir, repo)
	if !git.HasCommit(ctx, repoDir, pin.Revision) {
		return fmt.Errorf("%w: %s@%s not in cache %s (run `octoctl octo pull` first)", git.ErrNotFound, repo, shortRev(pin.Revision), repoDir)
	}

	modPrefix, err := git.DetectModuleRoot(ctx, repoDir, pin.Revision)
	if err != nil {
		return fmt.Errorf("detecting module root in %s: %w", repo, err)
	}

	verified, err := trust.VerifyCommit(ctx, repoDir, pin.Revision, trusted, modPrefix)
	if err != nil {
		return fmt.Errorf("verifying %s@%s: %w", repo, shortRev(pin.Revision), err)
	}

	_, err = fmt.Fprintf(eng.Out, "%s: %s verified (signed by %s %s)\n", repo, shortRev(pin.Revision), verified.SignerName, verified.Fingerprint)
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
			return fmt.Errorf("%w: %s %s pinned for %s does not exist at %s", git.ErrNotFound, repo, versionedPath, tv.Target, shortRev(pin.Revision))
		}

		_, err = fmt.Fprintf(eng.Out, "  %s: %s present at %s\n", tv.Target, versionedPath, shortRev(pin.Revision))
		if err != nil {
			return err
		}
	}

	return nil
}
