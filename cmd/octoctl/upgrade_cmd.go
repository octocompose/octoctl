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
				Name:  "chart",
				Usage: "Upgrade only the chart instance with this ref (all charts when omitted)",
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
			rawTo := strings.TrimSpace(cmd.String("to"))
			if rawTo != "" {
				goal, err = git.ParseVersion(rawTo)
				if err != nil {
					return err
				}
			}

			return runUpgrade(ctx, eng, target, op.Name(), cacheDir, goal, strings.TrimSpace(cmd.String("chart")), cmd.Bool("dry-run"))
		},
	}
}

// plannedStep is one preflight-rendered upgrade step of one chart.
type plannedStep struct {
	version   git.Version
	initHooks []render.InitHook
}

// chartPlan is one chart instance's upgrade: pins, planned steps, and
// last completed version for rollback. subpath is the effective chart
// subpath (the ref's subpath, or the vendor namespace octo/ for bare refs).
type chartPlan struct {
	chart         render.Chart
	ref           git.Ref
	subpath       string
	curVer        git.Version
	steps         []git.Version
	preflight     []plannedStep
	lastCompleted git.Version
}

func runUpgrade(
	ctx context.Context,
	eng *octo.Engine,
	target string,
	opName string,
	cacheDir string,
	goal git.Version,
	chartSel string,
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
	if len(curRes.Charts) == 0 {
		return fmt.Errorf("deployment has no x-octocompose.charts configured")
	}

	// Dedupe instances by (repo, subpath): two instances of one chart share
	// one pin and one upgrade.
	var plans []*chartPlan
	seen := make(map[string]bool)
	for _, ch := range curRes.Charts {
		ref, err := git.ResolveRef(ctx, ch.Ref, curRes.Octoctl.Repos.Rewrite)
		if err != nil {
			return fmt.Errorf("upgrade requires a Git chart reference: %w", err)
		}
		key := ref.Repo + "\x00" + ref.Subpath
		if seen[key] {
			continue
		}
		seen[key] = true
		plans = append(plans, &chartPlan{chart: ch, ref: ref})
	}

	// --chart selects one chart instance by ref (or repo[/subpath]); without
	// it, every chart upgrades.
	if chartSel != "" {
		var selected []*chartPlan
		for _, p := range plans {
			if chartSel == p.chart.Ref || chartSel == p.ref.Repo+"/"+p.ref.Subpath || (p.ref.Subpath == "" && chartSel == p.ref.Repo) {
				selected = append(selected, p)
			}
		}
		if len(selected) == 0 {
			refs := make([]string, 0, len(plans))
			for _, p := range plans {
				refs = append(refs, p.chart.Ref)
			}
			return fmt.Errorf("--chart %q matches no chart in this deployment (configured: %s)", chartSel, strings.Join(refs, ", "))
		}
		plans = selected
	}

	if goal.Semver != "" && len(plans) > 1 {
		refs := make([]string, 0, len(plans))
		for _, p := range plans {
			refs = append(refs, p.chart.Ref)
		}
		return fmt.Errorf("--to applies to a single chart; use --chart to select one of: %s", strings.Join(refs, ", "))
	}

	// Per repo: one source pin, one sync, one trust-chain verification.
	type repoPlan struct {
		repo           string
		pin            git.SourcePin
		repoDir        string
		branch         string
		newRev         string
		modPrefix      string
		signersDir     string
		trustedSigners []trust.Signer
		signersSynced  bool
		charts         []*chartPlan
	}
	repos := make(map[string]*repoPlan)
	var repoOrder []string
	for _, p := range plans {
		rp, ok := repos[p.ref.Repo]
		if !ok {
			oldPin, err := git.ReadSourcePin(eng.Cwd, p.ref.Repo)
			if err != nil {
				return err
			}
			cloneURL := oldPin.URL
			rewritten := config.RewriteRepo(p.ref.Repo, curRes.Octoctl.Repos.Rewrite)
			if rewritten != p.ref.Repo {
				cloneURL = git.ResolveCloneURL(p.ref.Repo, curRes.Octoctl.Repos.Rewrite)
			}
			repoDir, branch, newRev, err := git.Sync(ctx, cacheDir, p.ref.Repo, cloneURL, oldPin.Branch)
			if err != nil {
				return err
			}
			modPrefix, err := git.DetectModuleRoot(ctx, repoDir, newRev)
			if err != nil {
				return fmt.Errorf("detecting module root in %s: %w", p.ref.Repo, err)
			}
			trustedSigners, err := trust.LoadSigners(trust.SignersDir(eng.Cwd, p.ref.Repo))
			if err != nil {
				return err
			}
			_, _, err = trust.VerifyChain(ctx, repoDir, oldPin.Revision, newRev, trustedSigners, modPrefix)
			if err != nil {
				return fmt.Errorf("verifying upgrade trust chain for %s: %w", p.ref.Repo, err)
			}
			rp = &repoPlan{
				repo:           p.ref.Repo,
				pin:            oldPin,
				repoDir:        repoDir,
				branch:         branch,
				newRev:         newRev,
				modPrefix:      modPrefix,
				signersDir:     trust.SignersDir(eng.Cwd, p.ref.Repo),
				trustedSigners: trustedSigners,
			}
			repos[p.ref.Repo] = rp
			repoOrder = append(repoOrder, p.ref.Repo)
		}
		rp.charts = append(rp.charts, p)

		subpath := p.ref.Subpath
		if subpath == "" {
			subpath = git.ModuleRootPrefix
		}
		p.subpath = subpath

		curVer, err := git.ReadTargetVersion(eng.Cwd, target, p.ref.Repo, p.subpath)
		if err != nil {
			return err
		}
		available, err := git.DiscoverVersionsAt(ctx, rp.repoDir, rp.newRev, subpath)
		if err != nil {
			return err
		}
		steps, err := git.PlanUpgrade(curVer, available, goal)
		if err != nil {
			return err
		}
		p.curVer = curVer
		p.steps = steps
		p.lastCompleted = curVer
	}

	allUpToDate := true
	for _, p := range plans {
		if len(p.steps) > 0 {
			allUpToDate = false
			break
		}
	}
	if allUpToDate {
		if len(plans) == 1 {
			_, err = fmt.Fprintf(eng.Out, "already up to date (%s: %s)\n", target, plans[0].curVer.String())
			return err
		}
		parts := make([]string, 0, len(plans))
		for _, p := range plans {
			parts = append(parts, fmt.Sprintf("%s: %s", p.chart.Ref, p.curVer.String()))
		}
		_, err = fmt.Fprintf(eng.Out, "already up to date (%s: %s)\n", target, strings.Join(parts, ", "))
		return err
	}

	// chartDirAt returns the repo working-tree dir for a chart at a version.
	chartDirAt := func(rp *repoPlan, p *chartPlan, ver git.Version) string {
		return filepath.Join(rp.repoDir, filepath.FromSlash(p.subpath+"/"+ver.String()))
	}

	// checkoutFor checks out every chart path of every repo at the versions
	// used by one preflight render (batched: one sparse-checkout set per repo).
	checkoutFor := func(versions map[*chartPlan]git.Version) error {
		for _, repo := range repoOrder {
			rp := repos[repo]
			var paths []string
			for _, p := range rp.charts {
				paths = append(paths, p.subpath+"/"+versions[p].String())
			}
			err := git.Checkout(ctx, rp.repoDir, rp.newRev, paths...)
			if err != nil {
				return err
			}
		}
		return nil
	}

	// Preflight-render EVERY step of EVERY chart before touching any pin, plus
	// one final render of the fully upgraded combination.
	for _, p := range plans {
		rp := repos[p.ref.Repo]
		for _, step := range p.steps {
			versions := make(map[*chartPlan]git.Version, len(plans))
			for _, q := range plans {
				versions[q] = q.curVer
			}
			versions[p] = step
			err := checkoutFor(versions)
			if err != nil {
				return fmt.Errorf("preflight checkout %s: %w", step.String(), err)
			}

			stepRes, preflightErr := render.Build(ctx, render.Options{
				Cwd:              eng.Cwd,
				Target:           target,
				GlobalConfigPath: eng.GlobalConfigPath,
				CacheDir:         cacheDir,
				ChartDirs:        map[string]string{p.chart.Ref: chartDirAt(rp, p, step)},
				DryRun:           true,
			})
			if preflightErr != nil {
				if len(plans) == 1 {
					return fmt.Errorf("preflight render failed at step %s: %w", step.String(), preflightErr)
				}
				return fmt.Errorf("preflight render failed at %s step %s: %w", p.chart.Ref, step.String(), preflightErr)
			}
			p.preflight = append(p.preflight, plannedStep{version: step, initHooks: stepRes.InitHooks})
		}
	}
	finalVersions := make(map[*chartPlan]git.Version, len(plans))
	for _, p := range plans {
		if len(p.steps) > 0 {
			finalVersions[p] = p.steps[len(p.steps)-1]
		} else {
			finalVersions[p] = p.curVer
		}
	}
	err = checkoutFor(finalVersions)
	if err != nil {
		return err
	}
	finalDirs := make(map[string]string, len(plans))
	for _, p := range plans {
		finalDirs[p.chart.Ref] = chartDirAt(repos[p.ref.Repo], p, finalVersions[p])
	}
	if _, err := render.Build(ctx, render.Options{
		Cwd:              eng.Cwd,
		Target:           target,
		GlobalConfigPath: eng.GlobalConfigPath,
		CacheDir:         cacheDir,
		ChartDirs:        finalDirs,
		DryRun:           true,
	}); err != nil {
		return fmt.Errorf("preflight render failed for the fully upgraded combination: %w", err)
	}

	if dryRun {
		if len(plans) == 1 {
			stepNames := make([]string, 0, len(plans[0].steps)+1)
			stepNames = append(stepNames, plans[0].curVer.String())
			for _, s := range plans[0].steps {
				stepNames = append(stepNames, s.String())
			}
			_, err = fmt.Fprintf(eng.Out, "upgrade plan (%s): %s\n", target, strings.Join(stepNames, " -> "))
			return err
		}
		_, err = fmt.Fprintf(eng.Out, "upgrade plan (%s):\n", target)
		if err != nil {
			return err
		}
		for _, p := range plans {
			stepNames := make([]string, 0, len(p.steps)+1)
			stepNames = append(stepNames, p.curVer.String())
			for _, s := range p.steps {
				stepNames = append(stepNames, s.String())
			}
			_, err = fmt.Fprintf(eng.Out, "  %s: %s\n", p.chart.Ref, strings.Join(stepNames, " -> "))
			if err != nil {
				return err
			}
		}
		return nil
	}

	// Apply chart by chart in declaration order. All-or-nothing: any failure
	// rolls every chart's version pin back to its pre-upgrade version and
	// every written repo's source pin and signers back to the old state.
	var writtenRepos []*repoPlan
	rollbackAll := func() {
		for _, p := range plans {
			_ = git.WriteTargetVersion(eng.Cwd, target, p.ref.Repo, p.subpath, p.curVer)
		}
		for _, rp := range writtenRepos {
			_ = git.WriteSourcePin(eng.Cwd, rp.repo, rp.pin)
			if rp.signersSynced {
				_ = trust.ReplaceSigners(rp.signersDir, rp.trustedSigners)
			}
		}
		_, _ = fmt.Fprintf(eng.Out, "all version pins, source pins, and signers restored to their pre-upgrade state\n")
	}

	for _, p := range plans {
		rp := repos[p.ref.Repo]
		if !slices.Contains(writtenRepos, rp) {
			newSignersHash, signersSynced, err := syncSignersOnHashChange(ctx, rp.repoDir, rp.newRev, rp.signersDir, rp.pin.SignersHash, rp.modPrefix)
			if err != nil {
				return fmt.Errorf("syncing signers for %s@%s: %w", rp.repo, shortRev(rp.newRev), err)
			}
			rp.signersSynced = signersSynced

			err = git.WriteSourcePin(eng.Cwd, rp.repo, git.SourcePin{
				URL:         rp.pin.URL,
				Branch:      rp.branch,
				Revision:    rp.newRev,
				SignersHash: newSignersHash,
				Aliases:     rp.pin.Aliases,
			})
			if err != nil {
				rollbackAll()
				return err
			}
			writtenRepos = append(writtenRepos, rp)
		}

		for _, ps := range p.preflight {
			err = git.WriteTargetVersion(eng.Cwd, target, p.ref.Repo, p.subpath, ps.version)
			if err != nil {
				rollbackAll()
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
				rollbackAll()
				return opErr
			}

			runErr := stepOp.Run(ctx, target)
			if runErr != nil {
				rollbackAll()
				if len(plans) == 1 {
					return fmt.Errorf("upgrade step %s failed (target remains at %s): %w; all pins and signers restored to their pre-upgrade state", ps.version.String(), p.curVer.String(), runErr)
				}
				return fmt.Errorf("upgrade step %s of %s failed: %w; all pins and signers restored to their pre-upgrade state", ps.version.String(), p.chart.Ref, runErr)
			}

			p.lastCompleted = ps.version
			if len(plans) == 1 {
				_, _ = fmt.Fprintf(eng.Out, "upgraded %s to %s\n", target, ps.version.String())
			} else {
				_, _ = fmt.Fprintf(eng.Out, "upgraded %s (%s) to %s\n", target, p.chart.Ref, ps.version.String())
			}
		}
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
