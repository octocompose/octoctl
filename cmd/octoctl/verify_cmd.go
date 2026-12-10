package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/trust"
)

func verifyCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:     "verify",
		Category: "Deployment",
		Usage:    "Verify pinned chart sources, or a whole chart repo (--repo): every commit on every ref against its own signers/, plus CUE validation of all chart versions at the tip",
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

// verifyRemoteRepo syncs an arbitrary chart repo into the cache (all refs, with tags) and
// verifies every commit reachable from every ref against the signer set active at that
// commit, then CUE-validates every chart version at the default-branch tip.
func verifyRemoteRepo(ctx context.Context, eng *octo.Engine, cacheDir string, repo string, repoRewrites map[string]string) error {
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
		return fmt.Errorf("verifying %s@%s: %w", repo, shortRev(headRev), err)
	}
	activeSigners := 0
	for _, s := range tipSigners {
		if !s.Revoked() {
			activeSigners++
		}
	}

	_, err = fmt.Fprintf(eng.Out, "%s: %d commits across %d refs verified, %d active signer(s), tip %s (%s) signed by %s %s\n",
		repo, res.Commits, res.Refs, activeSigners, shortRev(headRev), branch, verified.SignerName, verified.Fingerprint)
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
			err = validateChartDir(filepath.Join(repoDir, filepath.FromSlash(dir)))
			if err != nil {
				return fmt.Errorf("chart version %s at %s: %w", dir, shortRev(headRev), err)
			}
		}
	}

	_, err = fmt.Fprintf(eng.Out, "%d chart versions valid at %s\n", len(versionDirs), shortRev(headRev))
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
		out, err := git.Run(ctx, repoDir, "ls-tree", "-d", "--name-only", rev, appsPath+"/")
		if err != nil {
			return nil, fmt.Errorf("listing apps at %s: %w", shortRev(rev), err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if line == "" {
				continue
			}
			appPath := strings.TrimSpace(line)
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
