// Package upgrade steps a deployment across chart versions with per-step
// preflight rendering and rollback of pins and builds.
package upgrade

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/octocompose/octoctl/internal/shared"

	octogit "github.com/octocompose/octo/git"
	"github.com/octocompose/octo/progress"

	"github.com/octocompose/octoctl/internal/builds"
	"github.com/octocompose/octoctl/internal/lock"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/operator"
	"github.com/octocompose/octoctl/internal/render"
)

// Options carries what the upgrade command reads.
type Options struct {
	Target          string
	OpName          string
	CacheDir        string
	Goal            shared.Version
	ChartSel        string
	DryRun          bool
	KeepFailed      bool
	NoBackup        bool
	Force           bool
	ContextResolver func(ctx context.Context, target string) (string, error)
}

// chartPlan is one chart instance's upgrade: pins, planned steps, and
// last completed version for rollback. subpath is the effective chart
// subpath (the ref's subpath, or the vendor namespace octo/ for bare refs).
type upgradeStep struct {
	ver          shared.Version
	warnings     []string
	deprecations []string
	info         []string
}

type chartPlan struct {
	chart         render.Chart
	ref           shared.Ref
	subpath       string
	curVer        shared.Version
	steps         []upgradeStep
	lastCompleted shared.Version
}

// Run applies the upgrade plan for the deployment in eng.Cwd, one preflight-rendered
// step per chart, each rendered into a staging dir and swapped in only once its
// up succeeds. Any failure restores pins and redeploys the restored build.
func Run(ctx context.Context, eng *octo.Engine, opts Options) error {
	prog := eng.Progress
	if prog == nil {
		prog = progress.Quiet(eng.Err)
	}
	prog.Start(ctx, "upgrade")
	upgradeOK := false
	defer func() {
		prog.Done(upgradeOK)
	}()

	curRes, err := render.Build(ctx, render.Options{
		Cwd:               eng.Cwd,
		Target:            opts.Target,
		GlobalConfigPath:  eng.GlobalConfigPath,
		ContextResolver:   opts.ContextResolver,
		CacheDir:          opts.CacheDir,
		RuntimeExtensions: eng.RuntimeExtensions,
		DryRun:            true,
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
		ref, err := shared.ResolvePinnedRef(ctx, eng.Cwd, ch.Ref, curRes.Octoctl.Repos.Rewrite)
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
	if opts.ChartSel != "" {
		var selected []*chartPlan
		for _, p := range plans {
			if opts.ChartSel == p.chart.Ref || opts.ChartSel == p.ref.Repo+"/"+p.ref.Subpath || (p.ref.Subpath == "" && opts.ChartSel == p.ref.Repo) {
				selected = append(selected, p)
			}
		}
		if len(selected) == 0 {
			refs := make([]string, 0, len(plans))
			for _, p := range plans {
				refs = append(refs, p.chart.Ref)
			}
			return fmt.Errorf("--chart %q matches no chart in this deployment (configured: %s)", opts.ChartSel, strings.Join(refs, ", "))
		}
		plans = selected
	}

	if opts.Goal.Semver != "" && len(plans) > 1 {
		refs := make([]string, 0, len(plans))
		for _, p := range plans {
			refs = append(refs, p.chart.Ref)
		}
		return fmt.Errorf("--to applies to a single chart; use --chart to select one of: %s", strings.Join(refs, ", "))
	}

	// Per repo: one source pin, one sync, one trust-chain verification.
	type repoPlan struct {
		repo      string
		pin       shared.SourcePin
		repoDir   string
		branch    string
		newRev    string
		modPrefix string
		result    octogit.Result
		charts    []*chartPlan
	}
	repos := make(map[string]*repoPlan)
	var repoOrder []string
	for _, p := range plans {
		rp, ok := repos[p.ref.Repo]
		if !ok {
			oldPin, err := shared.ReadSourcePin(eng.Cwd, p.ref.Repo)
			if err != nil {
				return err
			}
			cloneURL := oldPin.URL
			rewritten := shared.RewriteRepo(p.ref.Repo, curRes.Octoctl.Repos.Rewrite)
			if rewritten != p.ref.Repo {
				cloneURL = shared.ResolveCloneURL(p.ref.Repo, curRes.Octoctl.Repos.Rewrite)
			}
			prog.On(progress.Event{ID: p.ref.Repo, Text: "Syncing", Status: progress.Working})
			repoDir, branch, newRev, err := octogit.Sync(ctx, opts.CacheDir, p.ref.Repo, cloneURL, oldPin.Branch)
			if err != nil {
				prog.On(progress.Event{ID: p.ref.Repo, Text: "Sync failed", Status: progress.Error})
				return err
			}
			modPrefix, err := shared.DetectModuleRoot(ctx, repoDir, newRev)
			if err != nil {
				prog.On(progress.Event{ID: p.ref.Repo, Text: "Module root failed", Status: progress.Error})
				return fmt.Errorf("detecting module root in %s: %w", p.ref.Repo, err)
			}
			prog.On(progress.Event{ID: p.ref.Repo, Text: "Verifying trust chain", Status: progress.Working})
			cfg := octogit.Config{Dir: repoDir, Prefix: modPrefix, Pin: oldPin.SignersHash}
			res, err := octogit.Verify(ctx, cfg, oldPin.Revision, newRev)
			if err != nil {
				prog.On(progress.Event{ID: p.ref.Repo, Text: "Trust chain failed", Status: progress.Error})
				return fmt.Errorf("verifying upgrade trust chain for %s: %w", p.ref.Repo, err)
			}
			prog.On(progress.Event{ID: p.ref.Repo, Text: "Verified", Status: progress.Done})
			rp = &repoPlan{
				repo:      p.ref.Repo,
				pin:       oldPin,
				repoDir:   repoDir,
				branch:    branch,
				newRev:    newRev,
				modPrefix: modPrefix,
				result:    res,
			}
			repos[p.ref.Repo] = rp
			repoOrder = append(repoOrder, p.ref.Repo)
		}
		rp.charts = append(rp.charts, p)

		subpath := p.ref.Subpath
		if subpath == "" {
			subpath = shared.ModuleRootPrefix
		}
		p.subpath = subpath

		curVer, err := shared.ReadTargetVersion(eng.Cwd, opts.Target, p.ref.Repo, p.subpath)
		if err != nil {
			return err
		}
		available, err := shared.DiscoverVersionsAt(ctx, rp.repoDir, rp.newRev, subpath)
		if err != nil {
			return err
		}
		steps, err := PlanUpgrade(curVer, available, opts.Goal)
		if err != nil {
			return err
		}
		p.curVer = curVer
		p.steps = make([]upgradeStep, len(steps))
		for i, v := range steps {
			p.steps[i] = upgradeStep{ver: v}
		}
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
		if !opts.Force {
			upgradeOK = true
			prog.Done(true)
			if len(plans) == 1 {
				_, err = fmt.Fprintf(eng.Out, "already up to date (%s: %s)\n", opts.Target, plans[0].curVer.String())
				return err
			}
			parts := make([]string, 0, len(plans))
			for _, p := range plans {
				parts = append(parts, fmt.Sprintf("%s: %s", p.chart.Ref, p.curVer.String()))
			}
			_, err = fmt.Fprintf(eng.Out, "already up to date (%s: %s)\n", opts.Target, strings.Join(parts, ", "))
			return err
		}

		// Force with no version steps: render with manual context and run
		// pre-upgrade/post-upgrade phases from the live build. This is the
		// manual migration run. A dry run prints the phases and execs nothing.
		forceEng := eng.Clone(eng.Cwd, nil)
		forceEng.CacheDir = opts.CacheDir
		forceEng.Manual = true
		forceEng.SetContextResolver(opts.ContextResolver)

		res, err := forceEng.Render(ctx, opts.Target)
		if err != nil {
			return fmt.Errorf("rendering manual steps: %w", err)
		}

		steps := make([]render.Step, 0, len(res.Steps))
		for _, s := range res.Steps {
			steps = append(steps, render.Step{Phase: s.Phase, Address: s.Address, Service: s.Service})
		}

		if opts.DryRun {
			upgradeOK = true
			prog.Done(true)
			if len(steps) == 0 {
				_, err = fmt.Fprintf(eng.Out, "already up to date (%s); no manual steps declared\n", opts.Target)
				return err
			}
			_, err = fmt.Fprintf(eng.Out, "already up to date (%s); manual phases:\n", opts.Target)
			if err != nil {
				return err
			}
			for _, line := range phaseLines(steps) {
				_, err = fmt.Fprintf(eng.Out, "  %s\n", line)
				if err != nil {
					return err
				}
			}
			return err
		}

		op, err := operator.NewOperator(opts.OpName, forceEng)
		if err != nil {
			return err
		}

		ran := false
		for _, phase := range []string{"pre-upgrade", "post-upgrade"} {
			hasSteps := false
			for _, s := range res.Steps {
				if s.Phase == phase {
					hasSteps = true
					break
				}
			}
			if !hasSteps {
				continue
			}

			prog.Suspend()
			err = forceEng.RunPhase(ctx, opts.Target, op, res, phase, octo.RunPhaseOptions{})
			prog.Unsuspend()
			if err != nil {
				return err
			}
			ran = true
		}

		upgradeOK = true
		prog.Done(true)
		if ran {
			_, err = fmt.Fprintf(eng.Out, "already up to date (%s); ran manual phases\n", opts.Target)
		} else {
			_, err = fmt.Fprintf(eng.Out, "already up to date (%s); no manual steps declared\n", opts.Target)
		}
		return err
	}

	// chartDirAt returns the repo working-tree dir for a chart at a version.
	chartDirAt := func(rp *repoPlan, p *chartPlan, ver shared.Version) string {
		return filepath.Join(rp.repoDir, filepath.FromSlash(p.subpath+"/"+ver.String()))
	}

	// checkoutFor checks out every repo at its new revision.
	checkoutFor := func() error {
		for _, repo := range repoOrder {
			rp := repos[repo]
			err := octogit.Checkout(ctx, rp.repoDir, rp.newRev)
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
		preflightID := "preflight/" + p.chart.Ref
		prog.On(progress.Event{ID: preflightID, Text: "Preflight rendering", Status: progress.Working})
		for i := range p.steps {
			step := &p.steps[i]
			stepID := preflightID + "@" + step.ver.String()
			prog.On(progress.Event{ID: stepID, ParentID: preflightID, Text: "Rendering", Status: progress.Working})
			err := checkoutFor()
			if err != nil {
				prog.On(progress.Event{ID: stepID, ParentID: preflightID, Text: "Checkout failed", Status: progress.Error})
				prog.On(progress.Event{ID: preflightID, Text: "Failed", Status: progress.Error})
				return fmt.Errorf("preflight checkout %s: %w", step.ver.String(), err)
			}

			from := p.curVer
			if i > 0 {
				from = p.steps[i-1].ver
			}

			preflightRes, preflightErr := render.Build(ctx, render.Options{
				Cwd:               eng.Cwd,
				Target:            opts.Target,
				GlobalConfigPath:  eng.GlobalConfigPath,
				ContextResolver:   opts.ContextResolver,
				CacheDir:          opts.CacheDir,
				ChartDirs:         map[string]string{p.chart.Ref: chartDirAt(rp, p, step.ver)},
				DryRun:            true,
				RuntimeExtensions: eng.RuntimeExtensions,
				Manual:            opts.Force,
				StepContexts: map[string]shared.StepContext{
					p.chart.Ref: {From: from.String(), To: step.ver.String()},
				},
			})
			if preflightErr != nil {
				prog.On(progress.Event{ID: stepID, ParentID: preflightID, Text: "Render failed", Status: progress.Error})
				prog.On(progress.Event{ID: preflightID, Text: "Failed", Status: progress.Error})
				if len(plans) == 1 {
					return fmt.Errorf("preflight render failed at step %s: %w", step.ver.String(), preflightErr)
				}
				return fmt.Errorf("preflight render failed at %s step %s: %w", p.chart.Ref, step.ver.String(), preflightErr)
			}
			step.warnings = preflightRes.Warnings
			step.deprecations = preflightRes.Deprecations
			step.info = preflightRes.Info
			prog.On(progress.Event{ID: stepID, ParentID: preflightID, Text: "Valid", Status: progress.Done})
		}
		prog.On(progress.Event{ID: preflightID, Text: "Valid", Status: progress.Done})
	}
	finalVersions := make(map[*chartPlan]shared.Version, len(plans))
	for _, p := range plans {
		if len(p.steps) > 0 {
			finalVersions[p] = p.steps[len(p.steps)-1].ver
		} else {
			finalVersions[p] = p.curVer
		}
	}
	err = checkoutFor()
	if err != nil {
		return err
	}
	finalDirs := make(map[string]string, len(plans))
	finalContexts := make(map[string]shared.StepContext, len(plans))
	for _, p := range plans {
		finalDirs[p.chart.Ref] = chartDirAt(repos[p.ref.Repo], p, finalVersions[p])
		if len(p.steps) == 0 {
			continue
		}
		from := p.curVer
		if len(p.steps) > 1 {
			from = p.steps[len(p.steps)-2].ver
		}
		finalContexts[p.chart.Ref] = shared.StepContext{
			From: from.String(),
			To:   finalVersions[p].String(),
		}
	}
	finalRes, err := render.Build(ctx, render.Options{
		Cwd:               eng.Cwd,
		Target:            opts.Target,
		GlobalConfigPath:  eng.GlobalConfigPath,
		ContextResolver:   opts.ContextResolver,
		CacheDir:          opts.CacheDir,
		ChartDirs:         finalDirs,
		DryRun:            true,
		RuntimeExtensions: eng.RuntimeExtensions,
		Manual:            opts.Force,
		StepContexts:      finalContexts,
	})
	if err != nil {
		return fmt.Errorf("preflight render failed for the fully upgraded combination: %w", err)
	}

	if opts.DryRun {
		upgradeOK = true
		prog.Done(true)
		if len(plans) == 1 {
			stepNames := make([]string, 0, len(plans[0].steps)+1)
			stepNames = append(stepNames, plans[0].curVer.String())
			for _, s := range plans[0].steps {
				stepNames = append(stepNames, s.ver.String())
			}
			_, err = fmt.Fprintf(eng.Out, "upgrade plan (%s): %s\n", opts.Target, strings.Join(stepNames, " -> "))
			if err != nil {
				return err
			}
		} else {
			_, err = fmt.Fprintf(eng.Out, "upgrade plan (%s):\n", opts.Target)
			if err != nil {
				return err
			}

			for _, p := range plans {
				stepNames := make([]string, 0, len(p.steps)+1)
				stepNames = append(stepNames, p.curVer.String())
				for _, s := range p.steps {
					stepNames = append(stepNames, s.ver.String())
				}

				_, err = fmt.Fprintf(eng.Out, "  %s: %s\n", p.chart.Ref, strings.Join(stepNames, " -> "))
				if err != nil {
					return err
				}
			}
		}

		// The phases are the fully upgraded combination's: pre-upgrade runs from
		// each staged step, which a dry run cannot render one version at a time.
		for _, line := range phaseLines(finalRes.Phases) {
			_, err = fmt.Fprintf(eng.Out, "  %s\n", line)
			if err != nil {
				return err
			}
		}

		for _, p := range plans {
			for _, s := range p.steps {
				if len(s.warnings) == 0 && len(s.deprecations) == 0 && len(s.info) == 0 {
					continue
				}
				if len(plans) > 1 || len(p.steps) > 1 {
					_, err = fmt.Fprintf(eng.Out, "%s (%s):\n", p.chart.Ref, s.ver.String())
					if err != nil {
						return err
					}
				}
				err = render.PrintMessages(eng.Out, nil, s.warnings, s.deprecations, s.info)
				if err != nil {
					return err
				}
			}
		}

		return nil
	}

	err = shared.VerifyDeployment(ctx, eng.Cwd)
	if err != nil {
		return err
	}

	// One writer per target for the whole run: rollback redeploys the build the
	// restored pins render, so the lock cannot be per step.
	lockCtx, cancelLock := context.WithTimeout(ctx, lock.DefaultWait)
	targetLock, err := builds.Lock(lockCtx, eng.Cwd, opts.Target)
	cancelLock()
	if err != nil {
		return err
	}
	defer func() { _ = targetLock.Release() }()

	// Apply chart by chart in declaration order. All-or-nothing: any failure
	// restores every chart's version pin to its pre-upgrade version, every
	// written repo's source pin to the old state, and redeploys the
	// build those restored pins render.
	var writtenRepos []*repoPlan
	var deployed bool
	var backupName string
	var backupDone bool
	var preBackupFiles []string

	// deploy runs one up against the build rendered into staging.
	deploy := func(ctx context.Context, e *octo.Engine, staging string) error {
		e.BuildDir = staging
		op, err := operator.NewOperator(opts.OpName, e)
		if err != nil {
			return err
		}

		if !e.StreamProgress || (opts.OpName != "docker" && opts.OpName != "incus") {
			prog.Suspend()
			defer prog.Unsuspend()
		}

		return op.Run(ctx, opts.Target)
	}

	// bounce recreates the project's containers from the live build through
	// the operator's own compose CLI. Containers created from the staged
	// build hold mount sources into the swapped-away .new directory (the
	// engine resolves relative secret paths against the compose file's
	// directory at create time), so a later stop+start without recreate
	// fails on the dead path; down+up from the live build re-resolves them.
	// Runs once per upgrade after the post-upgrade render, and once at the
	// end of rollback, uniformly for every operator.
	bounce := func(ctx context.Context, e *octo.Engine) error {
		op, err := operator.NewOperator(opts.OpName, e)
		if err != nil {
			return err
		}

		if !e.StreamProgress || (opts.OpName != "docker" && opts.OpName != "incus") {
			prog.Suspend()
			defer prog.Unsuspend()
		}

		e.Args = []string{"down"}
		err = op.Run(ctx, opts.Target)
		if err != nil {
			return fmt.Errorf("down from the live build: %w", err)
		}
		e.Args = []string{"up", "-d", "--remove-orphans"}
		err = op.Run(ctx, opts.Target)
		if err != nil {
			return fmt.Errorf("up from the live build: %w", err)
		}
		return nil
	}

	// runPhase renders the build under e's BuildDir and runs one lifecycle phase
	// of it, so a phase always comes from the build it belongs to.
	runPhase := func(ctx context.Context, e *octo.Engine, phase string) error {
		res, err := e.Render(ctx, opts.Target)
		if err != nil {
			return fmt.Errorf("rendering %s steps: %w", phase, err)
		}

		if len(res.Steps) == 0 {
			return nil
		}

		op, err := operator.NewOperator(opts.OpName, e)
		if err != nil {
			return err
		}

		prog.Suspend()
		defer prog.Unsuspend()

		return e.RunPhase(ctx, opts.Target, op, res, phase, octo.RunPhaseOptions{})
	}

	newStepEngine := func() *octo.Engine {
		e := eng.Clone(eng.Cwd, []string{"up", "-d", "--remove-orphans"})
		e.CacheDir = opts.CacheDir
		e.SetContextResolver(opts.ContextResolver)

		return e
	}

	restorePinned := func() error {
		var errs error
		for _, p := range plans {
			err := shared.WriteTargetVersion(eng.Cwd, opts.Target, p.ref.Repo, p.subpath, p.curVer)
			if err != nil {
				errs = errors.Join(errs, fmt.Errorf("restoring version pin for %s: %w", p.chart.Ref, err))
			}
		}
		for _, rp := range writtenRepos {
			err := shared.WriteSourcePin(eng.Cwd, rp.repo, rp.pin)
			if err != nil {
				errs = errors.Join(errs, fmt.Errorf("restoring source pin for %s: %w", rp.repo, err))
			}
		}

		return errs
	}

	// rollback restores the pins, restores the pre-upgrade data backup when one
	// was taken, and redeploys the build the restored pins render. restored
	// reports whether every pin and signer write succeeded, so the caller only
	// claims it when it holds. A failed restore redeploys nothing, because the
	// render would read pins that are only half back. A failed redeploy is
	// reported, never retried.
	rollback := func() (restored bool, err error) {
		restoreErr := restorePinned()
		if restoreErr != nil {
			return false, restoreErr
		}
		_, _ = fmt.Fprintf(eng.Out, "all version pins and source pins restored to their pre-upgrade state\n")
		if !deployed {
			return true, nil
		}

		if backupName != "" {
			stopEng := newStepEngine()
			stopEng.Args = []string{"stop"}
			stopOp, opErr := operator.NewOperator(opts.OpName, stopEng)
			if opErr != nil {
				return true, opErr
			}
			stopErr := stopOp.Run(ctx, opts.Target)
			if stopErr != nil {
				return true, fmt.Errorf("stopping services before restoring backup %s: %w", backupName, stopErr)
			}

			restoreEng := newStepEngine()
			restoreOp, opErr := operator.NewOperator(opts.OpName, restoreEng)
			if opErr != nil {
				return true, opErr
			}
			b, ok := restoreOp.(octo.Backup)
			if !ok {
				return true, fmt.Errorf("%w: %s", octo.ErrNoBackupExtension, opts.OpName)
			}
			dataErr := b.Restore(ctx, opts.Target, "--name", backupName, "--yes")
			if dataErr != nil {
				return true, fmt.Errorf("restoring pre-upgrade backup %s: %w", backupName, dataErr)
			}
			_, _ = fmt.Fprintf(eng.Out, "restored pre-upgrade data backup %s\n", backupName)
		} else {
			_, _ = fmt.Fprintf(eng.Out, "no pre-upgrade data backup was taken; restoring pins only\n")
		}

		staging, err := builds.Stage(eng.Cwd, opts.Target)
		if err != nil {
			return true, err
		}

		runErr := deploy(ctx, newStepEngine(), staging)
		if runErr != nil {
			_ = builds.Discard(eng.Cwd, opts.Target)
			return true, fmt.Errorf("redeploying the restored build for %s: %w; running instances may be mixed", opts.Target, runErr)
		}

		err = builds.Swap(eng.Cwd, opts.Target)
		if err != nil {
			return true, err
		}
		rbEng := newStepEngine()
		bounceErr := bounce(ctx, rbEng)
		if bounceErr != nil {
			return true, fmt.Errorf("recreating containers from the restored build: %w", bounceErr)
		}
		return true, nil
	}

	if !opts.NoBackup && curRes.Octoctl.Backup != "off" {
		backupEng := newStepEngine()
		backupOp, opErr := operator.NewOperator(opts.OpName, backupEng)
		if opErr != nil {
			return opErr
		}
		_, ok := backupOp.(octo.Backup)
		if !ok {
			_, _ = fmt.Fprintf(eng.Err, "no backup extension on %s; continuing without a data backup\n", opts.OpName)
		} else {
			preRes, renderErr := backupEng.EnsureRendered(ctx, opts.Target)
			if renderErr != nil {
				return fmt.Errorf("preparing pre-upgrade backup: %w", renderErr)
			}
			preBackupFiles = preRes.Files()
		}
	}

	// An interrupt no longer ends the process here: a running engine gets it
	// and fails its step, and between two of them the loop rolls back.
	interrupted, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	for _, p := range plans {
		rp := repos[p.ref.Repo]
		if !slices.Contains(writtenRepos, rp) {
			err = shared.WriteSourcePin(eng.Cwd, rp.repo, shared.SourcePin{
				URL:         rp.pin.URL,
				Branch:      rp.branch,
				Revision:    rp.newRev,
				SignersHash: rp.result.Pin,
				Aliases:     rp.pin.Aliases,
			})
			if err != nil {
				_, rollbackErr := rollback()
				return errors.Join(err, rollbackErr)
			}
			writtenRepos = append(writtenRepos, rp)
		}

		for _, step := range p.steps {
			if interrupted.Err() != nil {
				_, rollbackErr := rollback()
				return errors.Join(fmt.Errorf("upgrade interrupted before step %s of %s", step.ver.String(), p.chart.Ref), rollbackErr)
			}
			stepID := p.chart.Ref + "@" + step.ver.String()
			prog.On(progress.Event{ID: p.chart.Ref, Text: "Upgrading", Status: progress.Working})
			prog.On(progress.Event{ID: stepID, ParentID: p.chart.Ref, Text: "Preparing", Status: progress.Working})
			err = builds.Recover(eng.Cwd, opts.Target)
			if err != nil {
				_, rollbackErr := rollback()
				return errors.Join(err, rollbackErr)
			}

			staging, err := builds.Stage(eng.Cwd, opts.Target)
			if err != nil {
				_, rollbackErr := rollback()
				return errors.Join(err, rollbackErr)
			}

			err = shared.WriteTargetVersion(eng.Cwd, opts.Target, p.ref.Repo, p.subpath, step.ver)
			if err != nil {
				_ = builds.Discard(eng.Cwd, opts.Target)
				_, rollbackErr := rollback()
				return errors.Join(err, rollbackErr)
			}

			stepEng := newStepEngine()
			stepEng.BuildDir = staging
			stepEng.ProgressParent = stepID
			stepEng.Manual = opts.Force
			// lastCompleted still holds the previous version here; it advances
			// only after this step swaps in successfully.
			stepEng.StepContexts = map[string]shared.StepContext{
				p.chart.Ref: {From: p.lastCompleted.String(), To: step.ver.String()},
			}

			preErr := runPhase(ctx, stepEng, "pre-upgrade")
			if preErr != nil {
				_ = builds.Discard(eng.Cwd, opts.Target)

				restored, rollbackErr := rollback()
				phaseErr := fmt.Errorf("pre-upgrade for %s failed: %w; nothing deployed, pins restored", step.ver.String(), preErr)
				if restored {
					phaseErr = fmt.Errorf("%w; source pins restored", phaseErr)
				}

				return errors.Join(phaseErr, rollbackErr)
			}

			if len(preBackupFiles) > 0 && !backupDone {
				backupDone = true
				backupEng := newStepEngine()
				backupEng.Files = preBackupFiles
				backupOp, opErr := operator.NewOperator(opts.OpName, backupEng)
				if opErr != nil {
					_ = builds.Discard(eng.Cwd, opts.Target)
					_, rollbackErr := rollback()
					return errors.Join(opErr, rollbackErr)
				}
				b, ok := backupOp.(octo.Backup)
				if ok {
					name := fmt.Sprintf("%s-%s", opts.Target, time.Now().UTC().Format("20060102T150405Z"))
					createErr := b.Create(ctx, opts.Target, "--name", name)
					if createErr != nil {
						_ = builds.Discard(eng.Cwd, opts.Target)
						_, rollbackErr := rollback()
						return errors.Join(fmt.Errorf("creating pre-upgrade backup %s: %w", name, createErr), rollbackErr)
					}
					backupName = name
				}
			}

			if interrupted.Err() != nil {
				_ = builds.Discard(eng.Cwd, opts.Target)
				_, rollbackErr := rollback()
				return errors.Join(fmt.Errorf("upgrade interrupted before deploying step %s of %s", step.ver.String(), p.chart.Ref), rollbackErr)
			}

			deployed = true
			runErr := deploy(ctx, stepEng, staging)
			if runErr != nil {
				var kept string
				var buildErr error
				if opts.KeepFailed {
					kept, buildErr = builds.Fail(eng.Cwd, opts.Target)
					if buildErr == nil {
						_, _ = fmt.Fprintf(eng.Out, "kept the failed build at %s\n", kept)
					}
				} else {
					buildErr = builds.Discard(eng.Cwd, opts.Target)
				}

				restored, rollbackErr := rollback()

				live := builds.Path(eng.Cwd, opts.Target)
				var stepErr error
				if len(plans) == 1 {
					stepErr = fmt.Errorf("upgrade step %s failed (target remains at %s): %w; live build is %s", step.ver.String(), p.curVer.String(), runErr, live)
				} else {
					stepErr = fmt.Errorf("upgrade step %s of %s failed: %w; live build is %s", step.ver.String(), p.chart.Ref, runErr, live)
				}
				if restored {
					stepErr = fmt.Errorf("%w; all pins restored to their pre-upgrade state", stepErr)
				}
				if kept != "" {
					stepErr = fmt.Errorf("%w; kept the failed build at %s", stepErr, kept)
				}

				return errors.Join(stepErr, buildErr, rollbackErr)
			}

			err = builds.Swap(eng.Cwd, opts.Target)
			if err != nil {
				_, rollbackErr := rollback()
				return errors.Join(fmt.Errorf("swapping the staged build into %s: %w", builds.Path(eng.Cwd, opts.Target), err), rollbackErr)
			}

			p.lastCompleted = step.ver
			prog.On(progress.Event{ID: stepID, ParentID: p.chart.Ref, Text: "Upgraded", Status: progress.Done})
			if len(plans) == 1 {
				_, _ = fmt.Fprintf(eng.Out, "upgraded %s to %s\n", opts.Target, step.ver.String())
			} else {
				_, _ = fmt.Fprintf(eng.Out, "upgraded %s (%s) to %s\n", opts.Target, p.chart.Ref, step.ver.String())
			}
			_ = render.PrintMessages(eng.Out, nil, step.warnings, step.deprecations, step.info)
		}
		prog.On(progress.Event{ID: p.chart.Ref, Text: "Upgraded", Status: progress.Done})
	}

	// post-upgrade runs once, against the build the swap left live: the
	// deployment is already upgraded, so a failure reports and stops rather
	// than rolling anything back.
	postEng := newStepEngine()
	postEng.Manual = opts.Force
	postErr := runPhase(ctx, postEng, "post-upgrade")
	if postErr != nil {
		return fmt.Errorf("%w; the upgrade itself completed, live build is %s", postErr, builds.Path(eng.Cwd, opts.Target))
	}

	bounceEng := newStepEngine()
	bounceErr := bounce(ctx, bounceEng)
	if bounceErr != nil {
		return fmt.Errorf("%w; the upgrade itself completed, live build is %s", bounceErr, builds.Path(eng.Cwd, opts.Target))
	}

	paths := []string{path.Join(shared.DeploymentDir, shared.TargetsDir, opts.Target, "versions")}
	for _, rp := range writtenRepos {
		paths = append(paths, path.Join(shared.DeploymentDir, shared.SourcesDir, rp.repo))
	}
	_, err = shared.CommitDeployment(ctx, eng.Cwd, "upgrade: "+opts.Target, paths...)
	if err != nil {
		return err
	}

	upgradeOK = true
	return nil
}

// phaseLines summarizes the lifecycle steps an upgrade would run, one line per
// phase, in the order they run.
func phaseLines(steps []render.Step) []string {
	var lines []string
	var phase string
	var addresses []string
	flush := func() {
		if phase != "" {
			lines = append(lines, fmt.Sprintf("phase %s: %s", phase, strings.Join(addresses, ", ")))
		}
	}

	for _, step := range steps {
		if step.Phase != phase {
			flush()
			phase = step.Phase
			addresses = nil
		}

		addresses = append(addresses, step.Address)
	}

	flush()

	return lines
}
