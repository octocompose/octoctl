package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/octocompose/octo/progress"
	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/shared"
)

func runOctoCLI(ctx context.Context, eng *octo.Engine, leading globalFlags, args []string) error {
	targetFlags := func() []cli.Flag {
		return []cli.Flag{
			&cli.StringFlag{
				Name:    "target",
				Aliases: []string{"t"},
				Usage:   "Target name and optional operator (<name>[@<op>])",
			},
			&cli.StringFlag{
				Name:    "operator",
				Aliases: []string{"o"},
				Usage:   "Compose operator (incus, podman, docker)",
			},
		}
	}

	resolveCmdOp := func(ctx context.Context, cmd *cli.Command) (string, octo.Operator, error) {
		targetArg, operatorArg, err := mergeOctoFlags(leading, cmd)
		if err != nil {
			return "", nil, err
		}
		target, op, err := resolveForEngine(ctx, eng, targetArg, operatorArg, false)
		if err != nil {
			return "", nil, err
		}
		return target, op, nil
	}

	commands := []*cli.Command{
		{
			Name:     "config",
			Category: "Deployment",
			Usage:    "Validate, inspect, and diff rendered Compose configurations",
			Flags:    targetFlags(),
			Commands: []*cli.Command{
				{
					Name:  "validate",
					Usage: "Validate Compose file, overlays, and chart schema",
					Flags: append(targetFlags(), &cli.BoolFlag{
						Name:  "json",
						Usage: "Emit structured JSON output",
					}),
					Action: func(ctx context.Context, cmd *cli.Command) error {
						target, op, err := resolveCmdOp(ctx, cmd)
						if err != nil {
							return err
						}

						res, err := render.Build(ctx, render.Options{
							Cwd:               eng.Cwd,
							Target:            target,
							GlobalConfigPath:  eng.GlobalConfigPath,
							ContextResolver:   op.ContextName,
							DryRun:            true,
							RuntimeExtensions: eng.RuntimeExtensions,
						})
						if err != nil {
							return err
						}

						if cmd.Bool("json") {
							payload := struct {
								Valid        bool     `json:"valid"`
								Target       string   `json:"target"`
								Project      string   `json:"project"`
								Warnings     []string `json:"warnings,omitempty"`
								Deprecations []string `json:"deprecations,omitempty"`
								Info         []string `json:"info,omitempty"`
							}{
								Valid:        true,
								Target:       target,
								Project:      res.Project,
								Warnings:     res.Warnings,
								Deprecations: res.Deprecations,
								Info:         res.Info,
							}
							enc := json.NewEncoder(eng.Out)
							enc.SetIndent("", "  ")
							return enc.Encode(payload)
						}

						_, err = fmt.Fprintf(eng.Out, "valid (%s, project: %s)\n", target, res.Project)
						if err != nil {
							return err
						}
						return render.PrintMessages(eng.Out, nil, res.Warnings, res.Deprecations, res.Info)
					},
				},
				{
					Name:  "show",
					Usage: "Render merged compose.yaml to stdout without decrypting secrets",
					Flags: targetFlags(),
					Action: func(ctx context.Context, cmd *cli.Command) error {
						target, op, err := resolveCmdOp(ctx, cmd)
						if err != nil {
							return err
						}

						res, err := render.Build(ctx, render.Options{
							Cwd:               eng.Cwd,
							Target:            target,
							GlobalConfigPath:  eng.GlobalConfigPath,
							ContextResolver:   op.ContextName,
							DryRun:            true,
							RuntimeExtensions: eng.RuntimeExtensions,
						})
						if err != nil {
							return err
						}

						err = render.PrintMessages(eng.Err, nil, res.Warnings, res.Deprecations, res.Info)
						if err != nil {
							return err
						}

						_, err = eng.Out.Write(res.YAML)
						return err
					},
				},
				{
					Name:  "diff",
					Usage: "Show diff between last rendered build and current configuration",
					Flags: targetFlags(),
					Action: func(ctx context.Context, cmd *cli.Command) error {
						target, op, err := resolveCmdOp(ctx, cmd)
						if err != nil {
							return err
						}

						res, err := render.Build(ctx, render.Options{
							Cwd:               eng.Cwd,
							Target:            target,
							GlobalConfigPath:  eng.GlobalConfigPath,
							ContextResolver:   op.ContextName,
							DryRun:            true,
							RuntimeExtensions: eng.RuntimeExtensions,
						})
						if err != nil {
							return err
						}

						err = render.PrintMessages(eng.Err, nil, res.Warnings, res.Deprecations, res.Info)
						if err != nil {
							return err
						}

						oldYAML, err := readPreviousBuild(eng.Cwd, target, res.Project)
						if err != nil {
							return err
						}

						diff := shared.UnifiedDiff(
							filepath.Join("builds", target, res.Project, "compose.yaml"),
							"rendered/compose.yaml",
							oldYAML,
							res.YAML,
						)
						if diff == "" {
							return nil
						}

						_, err = eng.Out.Write([]byte(diff))
						return err
					},
				},
			},
		},
		trustCommand(eng),
		targetsCommand(eng),
		initCommand(eng, leading),
		pullCommand(eng),
		verifyCommand(eng),
		upgradeCommand(eng, leading),
		testCommand(eng, leading),
		backupCommand(eng, leading),
		secretsCommand(eng, leading),
		chartCommand(eng),
	}

	if version != "latest" && selfUpdateWritable() {
		su := selfUpdateCommand(eng)
		su.Category = "CLI"
		commands = append(commands, su)
	}

	app := &cli.Command{
		Name:                            "octoctl",
		ExitErrHandler:                  func(context.Context, *cli.Command, error) {},
		EnableShellCompletion:           true,
		ConfigureShellCompletionCommand: configureCompletionCommand,
		ShellComplete: func(_ context.Context, cmd *cli.Command) {
			if cmd.Args().Present() {
				return // engine flags and services are not ours to guess
			}
			for _, name := range octo.EngineCommands() {
				_, _ = fmt.Fprintln(cmd.Root().Writer, name)
			}
			_, _ = fmt.Fprintln(cmd.Root().Writer, "octo:OctoCompose management commands")
		},
		Writer:    eng.Out,
		ErrWriter: eng.Err,
		Commands: []*cli.Command{
			{
				Name:     "octo",
				Usage:    "OctoCompose management commands",
				Flags:    append(targetFlags(), progressFlag()),
				Commands: commands,
			},
		},
	}

	// Every command completes the values of the flags it accepts and defers
	// to urfave for the rest, so a command gaining --target needs no second
	// registration: the accepted flags are the table.
	err := app.Walk(func(c *cli.Command) error {
		if c == app {
			return nil // the root lists engine commands instead
		}
		c.ShellComplete = completeCommand(eng)
		if c.Action != nil {
			prevBefore := c.Before
			c.Before = func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
				mode := leading.progress
				sub := collectFlagValue(cmd, "progress")
				if sub != "" {
					mode = sub
				}
				p, progErr := resolveProgress(mode, eng.Err)
				if progErr != nil {
					return ctx, progErr
				}
				eng.Progress = p
				eng.StreamProgress = true
				if prevBefore != nil {
					return prevBefore(ctx, cmd)
				}
				return ctx, nil
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	attachSubcommandActions(app)

	argv := make([]string, 0, len(args)+1)
	argv = append(argv, "octoctl")
	argv = append(argv, args...)

	return app.Run(ctx, argv)
}

// attachSubcommandActions replaces urfave/cli's default subcommand fallback
// (which prints "No help topic for ..." and calls os.Exit(3)) with a clean
// error for unknown subcommands on every command group.
func attachSubcommandActions(cmd *cli.Command) {
	if len(cmd.Commands) > 0 && cmd.Action == nil {
		cmd.Action = func(_ context.Context, c *cli.Command) error {
			if c.NArg() > 0 {
				return fmt.Errorf("unknown command %q for %q (run `%s --help` for usage)", c.Args().First(), c.FullName(), c.FullName())
			}
			return cli.ShowSubcommandHelp(c)
		}
	}

	for _, sub := range cmd.Commands {
		attachSubcommandActions(sub)
	}
}

func mergeOctoFlags(leading globalFlags, cmd *cli.Command) (string, string, error) {
	targetArg := leading.target
	operatorArg := leading.operator

	subTarget := collectFlagValue(cmd, "target")
	if subTarget != "" {
		if leading.targetExplicit && leading.target != subTarget {
			return "", "", fmt.Errorf("%w: conflicting --target values %q and %q", octo.ErrConflictingTarget, leading.target, subTarget)
		}
		targetArg = subTarget
	}

	subOp := collectFlagValue(cmd, "operator")
	if subOp != "" {
		if leading.operatorExplicit && leading.operator != subOp {
			return "", "", fmt.Errorf("%w: conflicting --operator values %q and %q", octo.ErrConflictingOperator, leading.operator, subOp)
		}
		operatorArg = subOp
	}

	return targetArg, operatorArg, nil
}

func collectFlagValue(cmd *cli.Command, name string) string {
	var found string
	for _, c := range cmd.Lineage() {
		if c.IsSet(name) {
			val := c.String(name)
			if found == "" {
				found = val
			}
		}
	}

	return found
}

func readPreviousBuild(cwd string, target string, project string) ([]byte, error) {
	buildsRoot, err := os.OpenRoot(filepath.Join(cwd, "builds"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("opening builds dir: %w", err)
	}
	defer func() { _ = buildsRoot.Close() }()

	rel := filepath.Join(target, project, "compose.yaml")
	data, err := buildsRoot.ReadFile(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading previous build %s: %w", rel, err)
	}

	return data, nil
}

func progressFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    "progress",
		Usage:   "Progress output mode (auto, plain, json, quiet)",
		Sources: cli.EnvVars("OCTOCOMPOSE_PROGRESS", "INCUS_COMPOSE_PROGRESS", "COMPOSE_PROGRESS"),
	}
}

func resolveProgress(mode string, out io.Writer) (progress.Processor, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "auto":
		f, ok := out.(*os.File)
		if ok && term.IsTerminal(int(f.Fd())) && os.Getenv("TERM") != "dumb" && os.Getenv("CI") == "" {
			return progress.Auto(out), nil
		}
		return progress.Quiet(out), nil
	case "plain":
		return progress.Plain(out), nil
	case "json":
		return progress.JSON(out), nil
	case "quiet":
		return progress.Quiet(out), nil
	default:
		return nil, fmt.Errorf("unknown --progress mode %q (expected auto, plain, json, quiet)", mode)
	}
}
