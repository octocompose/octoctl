package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/operator"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/trust"
)

func upgradeCommand(eng *octo.Engine, leading globalFlags) *cli.Command {
	return &cli.Command{
		Name:     "upgrade",
		Category: "Deployment",
		Usage:    "Safely step a deployment across chart versions with preflight rendering and upgrade hooks",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "target",
				Aliases: []string{"t"},
				Usage:   "Target name and optional operator (<name>[@<op>])",
			},
			&cli.StringFlag{
				Name:    "operator",
				Aliases: []string{"o"},
				Usage:   "Compose operator (incus, nerdctl, podman, docker)",
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Preflight-render all upgrade steps without touching containers or pins",
			},
			&cli.StringFlag{
				Name:  "to",
				Usage: "Target chart version (<semver> or <semver>/r<N>); defaults to latest stable",
			},
			&cli.StringFlag{
				Name:  "cache-dir",
				Usage: "Override local Git chart cache directory",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			targetArg, operatorArg, err := mergeOctoFlags(leading, cmd)
			if err != nil {
				return err
			}

			target, op, err := resolveForEngine(ctx, eng, targetArg, operatorArg, false)
			if err != nil {
				return err
			}

			cacheDir := cmd.String("cache-dir")
			if cacheDir == "" {
				envCacheDir, _ := os.LookupEnv("OCTOCOMPOSE_CACHE_DIR")
				cacheDir = strings.TrimSpace(envCacheDir)
			}
			if cacheDir == "" {
				cacheDir, err = git.DefaultCacheDir()
				if err != nil {
					return err
				}
			}

			var goal git.Version
			if rawTo := strings.TrimSpace(cmd.String("to")); rawTo != "" {
				goal, err = git.ParseVersion(rawTo)
				if err != nil {
					return err
				}
			}

			return runUpgrade(ctx, eng, target, op.Name(), cacheDir, goal, cmd.Bool("dry-run"))
		},
	}
}

func runUpgrade(
	ctx context.Context,
	eng *octo.Engine,
	target string,
	opName string,
	cacheDir string,
	goal git.Version,
	dryRun bool,
) error {
	curRes, err := render.Build(ctx, render.Options{
		Cwd:              eng.Cwd,
		Target:           target,
		GlobalConfigPath: eng.GlobalConfigPath,
		CacheDir:         cacheDir,
		DryRun:           true,
	})
	if err != nil {
		return fmt.Errorf("evaluating current deployment: %w", err)
	}
	if curRes.ChartRef == "" {
		return fmt.Errorf("deployment has no x-octocompose.chart configured")
	}

	ref, err := git.ParseRef(curRes.ChartRef)
	if err != nil {
		return fmt.Errorf("upgrade requires a Git chart reference: %w", err)
	}

	oldPin, err := git.ReadSourcePin(eng.Cwd, ref.Repo)
	if err != nil {
		return err
	}
	curVer, err := git.ReadTargetVersion(eng.Cwd, target, ref.Repo, ref.Subpath)
	if err != nil {
		return err
	}

	trustedSigners, err := trust.LoadSigners(trust.SignersDir(eng.Cwd, ref.Repo))
	if err != nil {
		return err
	}

	cloneURL := oldPin.URL
	if rewritten := config.RewriteRepo(ref.Repo, curRes.Octoctl.Repos.Rewrite); rewritten != ref.Repo {
		cloneURL = git.ResolveCloneURL(ref.Repo, curRes.Octoctl.Repos.Rewrite)
	}

	repoDir, branch, newRev, err := git.Sync(ctx, cacheDir, ref.Repo, cloneURL, oldPin.Branch)
	if err != nil {
		return err
	}

	_, _, err = trust.VerifyChain(ctx, repoDir, oldPin.Revision, newRev, trustedSigners)
	if err != nil {
		return fmt.Errorf("verifying upgrade trust chain for %s: %w", ref.Repo, err)
	}

	available, err := git.DiscoverVersionsAt(ctx, repoDir, newRev, ref.Subpath)
	if err != nil {
		return err
	}

	steps, err := git.PlanUpgrade(curVer, available, goal)
	if err != nil {
		return err
	}
	if len(steps) == 0 {
		_, err = fmt.Fprintf(eng.Out, "already up to date (%s: %s)\n", target, curVer.String())
		return err
	}

	// Preflight-render EVERY step before touching any container or pin.
	type plannedStep struct {
		version   git.Version
		initHooks []render.InitHook
	}
	planned := make([]plannedStep, 0, len(steps))
	for _, step := range steps {
		chartRel := step.String()
		if ref.Subpath != "" {
			chartRel = ref.Subpath + "/" + step.String()
		}

		err = git.Checkout(ctx, repoDir, newRev, chartRel)
		if err != nil {
			return fmt.Errorf("preflight checkout %s: %w", step.String(), err)
		}

		stepRes, preflightErr := render.Build(ctx, render.Options{
			Cwd:              eng.Cwd,
			Target:           target,
			GlobalConfigPath: eng.GlobalConfigPath,
			CacheDir:         cacheDir,
			ChartDir:         filepath.Join(repoDir, filepath.FromSlash(chartRel)),
			DryRun:           true,
		})
		if preflightErr != nil {
			return fmt.Errorf("preflight render failed at step %s: %w", step.String(), preflightErr)
		}

		planned = append(planned, plannedStep{
			version:   step,
			initHooks: stepRes.InitHooks,
		})
	}

	stepNames := make([]string, 0, len(steps)+1)
	stepNames = append(stepNames, curVer.String())
	for _, s := range steps {
		stepNames = append(stepNames, s.String())
	}

	if dryRun {
		_, err = fmt.Fprintf(eng.Out, "upgrade plan (%s): %s\n", target, strings.Join(stepNames, " -> "))
		return err
	}

	signersDir := trust.SignersDir(eng.Cwd, ref.Repo)
	newSignersHash, signersSynced, err := syncSignersOnHashChange(ctx, repoDir, newRev, signersDir, oldPin.SignersHash)
	if err != nil {
		return fmt.Errorf("syncing signers for %s@%s: %w", ref.Repo, shortRev(newRev), err)
	}

	rollback := func(completed int, lastVer git.Version) {
		_ = git.WriteTargetVersion(eng.Cwd, target, ref.Repo, ref.Subpath, lastVer)
		if completed == 0 {
			_ = git.WriteSourcePin(eng.Cwd, ref.Repo, oldPin)
			if signersSynced {
				_ = trust.ReplaceSigners(signersDir, trustedSigners)
			}
		}
	}

	err = git.WriteSourcePin(eng.Cwd, ref.Repo, git.SourcePin{
		URL:         oldPin.URL,
		Branch:      branch,
		Revision:    newRev,
		SignersHash: newSignersHash,
	})
	if err != nil {
		if signersSynced {
			_ = trust.ReplaceSigners(signersDir, trustedSigners)
		}
		return err
	}

	lastCompleted := curVer
	completed := 0
	for _, ps := range planned {
		err = git.WriteTargetVersion(eng.Cwd, target, ref.Repo, ref.Subpath, ps.version)
		if err != nil {
			rollback(completed, lastCompleted)
			return err
		}

		stepEng := octo.NewEngine(eng.Cwd, []string{"up", "-d", "--remove-orphans"})
		stepEng.In = eng.In
		stepEng.Out = eng.Out
		stepEng.Err = eng.Err
		stepEng.GlobalConfigPath = eng.GlobalConfigPath
		stepEng.CacheDir = cacheDir

		hooks := filterUpgradeHooks(ps.initHooks, opName)
		if len(hooks) > 0 {
			stepEng.AddBefore(octo.ClassDeploy, func(hookCtx context.Context, _ octo.Class, hookTarget string, _ string, _ error) error {
				return executeUpgradeHooks(hookCtx, stepEng, opName, hookTarget, hooks)
			})
		}

		stepOp, opErr := operator.NewOperator(opName, stepEng)
		if opErr != nil {
			rollback(completed, lastCompleted)
			return opErr
		}

		runErr := stepOp.Run(ctx, target)
		if runErr != nil {
			rollback(completed, lastCompleted)
			return fmt.Errorf("upgrade step %s failed (target remains at %s): %w", ps.version.String(), lastCompleted.String(), runErr)
		}

		completed++
		lastCompleted = ps.version
		_, _ = fmt.Fprintf(eng.Out, "upgraded %s to %s\n", target, ps.version.String())
	}

	return nil
}

func filterUpgradeHooks(hooks []render.InitHook, opName string) []render.InitHook {
	var out []render.InitHook
	for _, h := range hooks {
		if h.On != "upgrade" && h.On != "always" {
			continue
		}
		if len(h.Operators) > 0 && !slices.Contains(h.Operators, opName) {
			continue
		}
		out = append(out, h)
	}

	return out
}

func executeUpgradeHooks(
	ctx context.Context,
	baseEng *octo.Engine,
	opName string,
	target string,
	hooks []render.InitHook,
) error {
	for _, h := range hooks {
		if h.Tool == "exec" || h.Tool == "run" {
			args := make([]string, 0, len(h.Args)+2)
			args = append(args, h.Tool, h.Service)
			args = append(args, h.Args...)

			hookEng := octo.NewEngine(baseEng.Cwd, args)
			hookEng.In = baseEng.In
			hookEng.Out = baseEng.Out
			hookEng.Err = baseEng.Err
			hookEng.GlobalConfigPath = baseEng.GlobalConfigPath
			hookEng.CacheDir = baseEng.CacheDir

			hookOp, err := operator.NewOperator(opName, hookEng)
			if err != nil {
				return err
			}
			err = hookOp.Run(ctx, target)
			if err != nil {
				return fmt.Errorf("upgrade hook %s on %s: %w", h.Tool, h.Service, err)
			}
			continue
		}

		err := baseEng.Exec(ctx, baseEng.Cwd, nil, h.Tool, h.Args...)
		if err != nil {
			return fmt.Errorf("upgrade hook %s on %s: %w", h.Tool, h.Service, err)
		}
	}

	return nil
}
