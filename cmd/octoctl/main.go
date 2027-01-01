// Package main provides the octoctl command-line entrypoint.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	octogit "github.com/octocompose/octo/git"
	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/operator"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/shared"
)

var version = "dev"

type globalFlags struct {
	target           string
	targetExplicit   bool
	operator         string
	operatorExplicit bool
	projectDir       string
	progress         string
	progressExplicit bool
}

func main() {
	cwd, err := os.Getwd()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	eng := octo.NewEngine(cwd, os.Args[1:])
	err = run(context.Background(), eng)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			os.Exit(exitErr.ExitCode())
		}
		// *exec.ExitError also satisfies cli.ExitCoder, so it is handled
		// above first; this branch is for exit codes a command chooses itself.
		var coder cli.ExitCoder
		if errors.As(err, &coder) {
			msg := coder.Error()
			if msg != "" {
				_, _ = fmt.Fprintf(os.Stderr, "error: %s\n", msg)
			}
			os.Exit(coder.ExitCode())
		}
		_, _ = fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, eng *octo.Engine) error {
	eng.RuntimeExtensions = extensions

	completion := completing(eng.Args)

	flags, rest, err := peelGlobalFlags(eng.Args)
	if err != nil && !completion {
		return err
	}

	if flags.projectDir != "" {
		dir := shared.ResolvePath(eng.Cwd, flags.projectDir)
		info, statErr := os.Stat(dir)
		if statErr != nil || !info.IsDir() {
			// A completing request stays silent on a bad -P; a real run reports it.
			if completion {
				return nil
			}
			if statErr != nil {
				return fmt.Errorf("project directory %s: %w", dir, statErr)
			}
			return fmt.Errorf("project directory %s is not a directory", dir)
		}
		eng.Cwd = dir
	}

	if completion {
		return complete(ctx, eng, flags, rest, err)
	}

	eng.Args = rest

	if len(rest) > 0 && rest[0] == "octo" {
		// Args after "octo" get octoctl's own global treatment so the
		// management CLI can be aliased: leading global flags are peeled and
		// merged (a value given after "octo" wins; two different explicit
		// values conflict), -P moves the working directory, and version
		// arguments print octoctl's own version line. Help arguments and
		// everything else still run the management CLI, which never reaches
		// the engine.
		post, rest2, postErr := peelFlags(rest[1:], globalFlags{})
		if postErr != nil {
			return postErr
		}
		flags, err = mergeGlobalFlags(flags, post)
		if err != nil {
			return err
		}
		if post.projectDir != "" {
			dir := shared.ResolvePath(eng.Cwd, post.projectDir)
			info, statErr := os.Stat(dir)
			if statErr != nil {
				return fmt.Errorf("project directory %s: %w", dir, statErr)
			}
			if !info.IsDir() {
				return fmt.Errorf("project directory %s is not a directory", dir)
			}
			eng.Cwd = dir
		}
		cmd, help := octo.FindCommand(rest2, nil)
		if cmd == "version" && !help {
			return printOctoVersion(eng.Out)
		}
		eng.RenderFunc = engineRender
		return runOctoCLI(ctx, eng, flags, append([]string{"octo"}, rest2...))
	}
	if len(rest) > 0 && rest[0] == "completion" {
		eng.RenderFunc = engineRender
		return runOctoCLI(ctx, eng, flags, rest)
	}

	eng.RenderFunc = func(ctx context.Context, opts octo.RenderOptions) (octo.RenderResult, error) {
		res, renderErr := engineRender(ctx, opts)
		if renderErr != nil {
			return res, renderErr
		}
		printErr := render.PrintMessages(eng.Err, nil, res.Warnings, res.Deprecations, nil)
		if printErr != nil {
			return octo.RenderResult{}, printErr
		}
		return res, nil
	}

	cmd, help := octo.FindCommand(eng.Args, nil)
	ownHelp := cmd == "" || cmd == "help"
	ownVersion := cmd == "version" && !help
	if ownHelp {
		err = printOctoHelp(eng.Out)
		if err != nil {
			return err
		}
	}
	if ownVersion {
		err = printOctoVersion(eng.Out)
		if err != nil {
			return err
		}
	}

	target, op, err := resolveForEngine(ctx, eng, flags.target, flags.operator, help || ownHelp || ownVersion)
	if err != nil {
		if errors.Is(err, octo.ErrNoOperator) && (ownHelp || ownVersion) {
			return nil
		}
		return err
	}

	eng.SetContextResolver(op.ContextName)

	cmd, help = octo.FindCommand(eng.Args, op.Renders)
	err = verifyBeforeEngine(ctx, eng, op, op.Renders(cmd) && !help)
	if err != nil {
		return err
	}

	if (op.Name() == "docker" || op.Name() == "incus") && octo.SupportsJSONProgress(eng.Args) {
		p, progErr := resolveProgress(flags.progress, eng.Err)
		if progErr != nil {
			return progErr
		}
		eng.Progress = p
		eng.StreamProgress = true
		eng.Progress.Start(ctx, cmd)
	} else if flags.progressExplicit {
		eng.Args = append([]string{"--progress", flags.progress}, eng.Args...)
	}

	err = op.Run(ctx, target)
	if eng.Progress != nil {
		eng.Progress.Done(err == nil)
	}
	if err != nil {
		return err
	}
	if cmd == "up" && !help {
		return render.PrintMessages(eng.Err, nil, nil, nil, eng.RenderInfo())
	}

	return nil
}

// verifyBeforeEngine refuses a deployment whose last commit does not verify. With
// renders it also warns about uncommitted changes, which the command would use.
func verifyBeforeEngine(ctx context.Context, eng *octo.Engine, op octo.Operator, renders bool) error {
	signed, err := shared.VerifyDeploymentHead(ctx, eng.Cwd)
	if err != nil {
		return fmt.Errorf("%w\nnothing was run; repair the repository with Git. The %s engine can still be called directly, for example to stop containers", err, op.Name())
	}
	if signed && renders {
		warnUncommitted(ctx, eng.Err, eng.Cwd)
	}

	return nil
}

// warnUncommitted names the files in dir the signature check did not cover. It
// never fails: a container's data directory may be unreadable.
func warnUncommitted(ctx context.Context, w io.Writer, dir string) {
	changed, err := octogit.ChangedFiles(ctx, dir)
	if err != nil {
		_, _ = fmt.Fprintf(w, "warning: cannot tell whether there are uncommitted changes: %v\n", err)
		return
	}
	if len(changed) == 0 {
		return
	}
	more := ""
	if len(changed) > 10 {
		more = fmt.Sprintf(" and %d more", len(changed)-10)
		changed = changed[:10]
	}
	_, _ = fmt.Fprintf(w, "warning: uncommitted changes, not covered by the signature check: %s%s\n", strings.Join(changed, ", "), more)
}

func peelGlobalFlags(args []string) (globalFlags, []string, error) {
	envTarget, _ := os.LookupEnv("OCTOCOMPOSE_TARGET")
	envOperator, _ := os.LookupEnv("OCTOCOMPOSE_OPERATOR")
	envProjectDir, _ := os.LookupEnv("OCTOCOMPOSE_PROJECT_DIRECTORY")
	envProgress := firstEnv("OCTOCOMPOSE_PROGRESS", "INCUS_COMPOSE_PROGRESS", "COMPOSE_PROGRESS")
	return peelFlags(args, globalFlags{
		target:     strings.TrimSpace(envTarget),
		operator:   strings.TrimSpace(envOperator),
		projectDir: strings.TrimSpace(envProjectDir),
		progress:   envProgress,
	})
}

// peelFlags peels leading global flags from args into flags, which carries any
// values already established: the environment for the root pass, empty for the
// pass after "octo" so the environment is not applied twice.
func peelFlags(args []string, flags globalFlags) (globalFlags, []string, error) {
	i := 0
	for i < len(args) {
		arg := args[i]
		name, val, hasEq := strings.Cut(arg, "=")

		switch name {
		case "--target", "-t":
			v, next, err := takeFlagValue(args, i, val, hasEq)
			if err != nil {
				// Keep the flags read so far: a completion request peels a
				// prefix and then fails on the flag whose value it completes.
				return flags, nil, err
			}
			flags.target = v
			flags.targetExplicit = true
			i = next
		case "--operator", "-o":
			v, next, err := takeFlagValue(args, i, val, hasEq)
			if err != nil {
				return flags, nil, err
			}
			flags.operator = v
			flags.operatorExplicit = true
			i = next
		case "--project-directory", "-P":
			v, next, err := takeFlagValue(args, i, val, hasEq)
			if err != nil {
				return flags, nil, err
			}
			flags.projectDir = v
			i = next
		case "--progress":
			v, next, err := takeFlagValue(args, i, val, hasEq)
			if err != nil {
				return flags, nil, err
			}
			flags.progress = v
			flags.progressExplicit = true
			i = next
		default:
			return flags, args[i:], nil
		}
	}

	return flags, nil, nil
}

// mergeGlobalFlags merges the flags peeled after "octo" into the ones peeled
// before it, with the same rules mergeOctoFlags applies between leading flags
// and subcommand flags: a value given after "octo" wins, and two different
// explicit values conflict.
func mergeGlobalFlags(pre, post globalFlags) (globalFlags, error) {
	merged := pre
	if post.target != "" {
		if pre.targetExplicit && pre.target != post.target {
			return merged, fmt.Errorf("%w: conflicting --target values %q and %q", octo.ErrConflictingTarget, pre.target, post.target)
		}
		merged.target = post.target
		merged.targetExplicit = true
	}
	if post.operator != "" {
		if pre.operatorExplicit && pre.operator != post.operator {
			return merged, fmt.Errorf("%w: conflicting --operator values %q and %q", octo.ErrConflictingOperator, pre.operator, post.operator)
		}
		merged.operator = post.operator
		merged.operatorExplicit = true
	}
	if post.progress != "" {
		merged.progress = post.progress
		merged.progressExplicit = true
	}
	if post.projectDir != "" {
		merged.projectDir = post.projectDir
	}
	return merged, nil
}

func firstEnv(names ...string) string {
	for _, name := range names {
		val, ok := os.LookupEnv(name)
		if ok && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}

	return ""
}

// takeFlagValue refuses the completion marker as a value; that error is the
// completion signal for a request completing the value of a leading flag,
// and cannot fire on a real command line (only a marker can occupy the slot).
func takeFlagValue(args []string, i int, inlineVal string, hasEq bool) (string, int, error) {
	if hasEq {
		return inlineVal, i + 1, nil
	}
	if i+1 >= len(args) || args[i+1] == shellCompletionFlag {
		return "", 0, fmt.Errorf("flag %s requires a value", args[i])
	}

	return args[i+1], i + 2, nil
}

func resolveForEngine(
	ctx context.Context,
	eng *octo.Engine,
	targetArg string,
	operatorArg string,
	projectless bool,
) (string, octo.Operator, error) {
	globalCfg, err := config.LoadGlobal(eng.GlobalConfigPath)
	if err != nil {
		return "", nil, err
	}

	projectName, deployOp := config.Peek(eng.Cwd)
	configuredOp := globalCfg.Operator
	if deployOp != "" {
		configuredOp = deployOp
	}

	projectHint := projectName
	if projectHint == "" && !projectless {
		_, discErr := config.Discover(eng.Cwd, "")
		if discErr == nil {
			projectHint = filepath.Base(eng.Cwd)
		}
	}

	return octo.Resolve(ctx, eng.Cwd, operator.All(eng), octo.ResolveOptions{
		TargetArg:    targetArg,
		OperatorArg:  operatorArg,
		ConfiguredOp: configuredOp,
		ProjectHint:  projectHint,
		Projectless:  projectless,
	})
}

func printOctoVersion(w io.Writer) error {
	_, err := fmt.Fprintf(w, "octoctl %s\n", version)
	return err
}

func printOctoHelp(w io.Writer) error {
	_, err := fmt.Fprintf(w, `octoctl %s - Compose lifecycle and chart manager

Leading global options (must appear before the Compose command; octoctl
consumes them and does NOT forward them to the engine):
  -t, --target <name>[@<op>]   Target name and optional operator [$OCTOCOMPOSE_TARGET]
  -o, --operator <op>          Compose operator (incus|podman|docker) [$OCTOCOMPOSE_OPERATOR]
  -P, --project-directory <d>  Specify an alternate working directory [$OCTOCOMPOSE_PROJECT_DIRECTORY]

octoctl completion <shell> emits a shell completion script (bash, zsh, fish, pwsh).

octo is reserved: "octoctl octo ..." runs the OctoCompose management commands
below and never reaches the engine. Everything else - including top-level
--help/--version and any flags after the subcommand - is forwarded verbatim to
the selected Compose engine (to pass an engine flag spelled like a global
option, put it after the subcommand: octoctl up --target x).

"octoctl octo" takes the same leading global options after octo and answers
--version/-v/version with the octoctl version line, so the management CLI can
be aliased: alias octo='octoctl octo'.

OctoCompose commands:
  octoctl octo init [<chart-ref> [dir]]     Initialize a deployment from a chart, or add a target
  octoctl octo pull [--repo <repo>]         Fetch and verify pinned chart sources
  octoctl octo verify [--repo <repo>]       Verify the deployment and its pins, or a whole chart repo
  octoctl octo upgrade [--dry-run]          Safely step a deployment across chart versions
  octoctl octo config validate [--json]     Validate compose file, overlays, and chart schema
  octoctl octo config show                  Render merged compose.yaml (secrets redacted)
  octoctl octo config diff                  Diff rendered compose.yaml against last build
  octoctl octo secrets edit <name>          Set a secret from a pipe or editor (.age in place)
  octoctl octo secrets encrypt <name>       Migrate a plaintext secret file to .age in place
  octoctl octo secrets rekey [path...]       Re-encrypt .age secrets for current recipients
  octoctl octo secrets generate-identity    Generate an age identity and pin its recipient
  octoctl octo trust add <source>          Add a deployment signer key (file, key line, or github:<user>)
  octoctl octo trust remove <signer>       Revoke a deployment signer key (time-bounded expiry)
  octoctl octo trust list                  List the deployment's own signer keys
  octoctl octo targets                     List the deployment's targets
  octoctl octo chart init [--repo] <dir>    Scaffold a new chart or charts monorepo root
  octoctl octo chart copy <from> [new]      Copy a chart version to a new revision/version
  octoctl octo chart push <dir>             Validate, SSH-sign, push a chart version, open a PR
  octoctl octo chart merge <pr-id>          Validate, SSH-sign, and merge a chart pull request
  octoctl octo chart revoke <signer>        Revoke a chart repository SSH signer key

`, version)
	return err
}

// engineRender adapts render.Build to the engine's injected render step.
func engineRender(ctx context.Context, opts octo.RenderOptions) (octo.RenderResult, error) {
	res, err := render.Build(ctx, render.Options{
		Cwd:               opts.Cwd,
		Target:            opts.Target,
		GlobalConfigPath:  opts.GlobalConfigPath,
		CacheDir:          opts.CacheDir,
		ContextResolver:   opts.ContextResolver,
		BuildDir:          opts.BuildDir,
		RuntimeExtensions: opts.RuntimeExtensions,
		Manual:            opts.Manual,
		StepContexts:      opts.StepContexts,
	})
	if err != nil {
		return octo.RenderResult{}, err
	}
	steps := make([]octo.Step, 0, len(res.Phases))
	for _, phase := range res.Phases {
		steps = append(steps, octo.Step{Phase: phase.Phase, Address: phase.Address, Service: phase.Service})
	}

	return octo.RenderResult{
		Project:      res.Project,
		ComposeFile:  res.ComposeFile,
		Overlays:     res.Overlays,
		EnvSecrets:   res.EnvSecrets,
		BuildDir:     res.BuildDir,
		Steps:        steps,
		Warnings:     res.Warnings,
		Deprecations: res.Deprecations,
		Info:         res.Info,
	}, nil
}
