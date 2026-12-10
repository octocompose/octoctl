package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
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
			&cli.StringFlag{
				Name:  "dir",
				Usage: "Local directory to vet (module-wide CUE vet + chart validation, no git/trust checks)",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			repoFilter := strings.TrimSpace(cmd.String("repo"))
			dirFilter := strings.TrimSpace(cmd.String("dir"))
			if dirFilter != "" && repoFilter != "" {
				return fmt.Errorf("--dir and --repo are mutually exclusive")
			}
			if dirFilter != "" {
				return verifyLocalDir(eng, resolvePath(eng.Cwd, dirFilter))
			}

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

// verifyLocalDir vets a local chart module on the working tree: module-wide
// CUE vet plus validateChartDir on every apps/<name>/v*/r*/ dir. No git or
// trust checks - local uncommitted work has no signatures yet.
func verifyLocalDir(eng *octo.Engine, dir string) error {
	moduleRoot := findChartRepoRoot(dir)
	if moduleRoot == "" {
		return fmt.Errorf("no cue.mod/module.cue found above %s", dir)
	}

	err := render.VetModule(moduleRoot)
	if err != nil {
		return fmt.Errorf("vetting module %s: %w", moduleRoot, err)
	}

	versionDirs, err := chartVersionDirs(moduleRoot)
	if err != nil {
		return err
	}
	for _, verDir := range versionDirs {
		err = validateChartDir(verDir)
		if err != nil {
			rel, relErr := filepath.Rel(moduleRoot, verDir)
			if relErr != nil {
				rel = verDir
			}
			return fmt.Errorf("chart version %s: %w", filepath.ToSlash(rel), err)
		}
	}

	_, err = fmt.Fprintf(eng.Out, "%s: module vets clean, %d chart versions valid\n", dir, len(versionDirs))
	return err
}

// chartVersionDirs lists every apps/<name>/<semver>/r<N> dir under moduleRoot
// on disk (vendor module roots keep versions directly under the module root).
func chartVersionDirs(moduleRoot string) ([]string, error) {
	appsDir := filepath.Join(moduleRoot, shared.AppsDir)
	if _, err := os.Stat(appsDir); err != nil {
		appsDir = moduleRoot
	}

	var dirs []string
	err := filepath.WalkDir(appsDir, func(dir string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) && dir == appsDir {
				return nil
			}
			return walkErr
		}
		if !d.IsDir() {
			return nil
		}
		versions, discErr := git.DiscoverVersions(dir)
		if discErr != nil {
			return discErr
		}
		for _, v := range versions {
			dirs = append(dirs, filepath.Join(dir, v.Semver, fmt.Sprintf("r%d", v.Revision)))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(dirs)
	return dirs, nil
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
	if err != nil {
		return err
	}

	// Whole-module vet at the tip: library/, packages/, and cross-package
	// imports are not covered by the per-version checks above. The cache clone
	// is sparse, so disable sparse-checkout to materialize the full tree first.
	_, err = git.Run(ctx, repoDir, "sparse-checkout", "disable")
	if err != nil {
		return fmt.Errorf("disabling sparse checkout: %w", err)
	}
	_, err = git.Run(ctx, repoDir, "checkout", "--detach", "--force", headRev)
	if err != nil {
		return fmt.Errorf("checking out full module at %s: %w", shortRev(headRev), err)
	}
	moduleRoot := filepath.Join(repoDir, filepath.FromSlash(modPrefix))
	err = render.VetModule(moduleRoot)
	if err != nil {
		return fmt.Errorf("vetting module at %s: %w", shortRev(headRev), err)
	}

	_, err = fmt.Fprintf(eng.Out, "module vets clean at %s\n", shortRev(headRev))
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
