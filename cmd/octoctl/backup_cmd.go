package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/octo"
)

func backupCommand(eng *octo.Engine, leading globalFlags) *cli.Command {
	targetFlags := []cli.Flag{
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

	subcommand := func(name string, usage string, call func(ctx context.Context, b octo.Backup, target string, args ...string) error) *cli.Command {
		return &cli.Command{
			Name:            name,
			Usage:           usage,
			SkipFlagParsing: true,
			Action: func(ctx context.Context, cmd *cli.Command) error {
				subFlags, passArgs, err := peelBackupFlags(cmd.Args().Slice())
				if err != nil {
					return err
				}

				targetArg, operatorArg, err := mergeOctoFlags(leading, cmd)
				if err != nil {
					return err
				}
				if subFlags.targetExplicit {
					if targetArg != "" && targetArg != subFlags.target {
						return fmt.Errorf("%w: conflicting --target values %q and %q", octo.ErrConflictingTarget, targetArg, subFlags.target)
					}
					targetArg = subFlags.target
				}
				if subFlags.operatorExplicit {
					if operatorArg != "" && operatorArg != subFlags.operator {
						return fmt.Errorf("%w: conflicting --operator values %q and %q", octo.ErrConflictingOperator, operatorArg, subFlags.operator)
					}
					operatorArg = subFlags.operator
				}

				target, op, err := resolveForEngine(ctx, eng, targetArg, operatorArg, false)
				if err != nil {
					return err
				}

				backupOp, ok := op.(octo.Backup)
				if !ok {
					return fmt.Errorf("%w: %s (backups are currently an incus-compose extension)", octo.ErrNoBackupExtension, op.Name())
				}

				err = verifyBeforeEngine(ctx, eng, op, false)
				if err != nil {
					return err
				}

				globalCfg, err := config.LoadGlobal(eng.GlobalConfigPath)
				if err != nil {
					return err
				}
				deployCfg, err := config.LoadDeploymentOctoctl(eng.Cwd, op.Name())
				if err != nil {
					return err
				}
				effective := config.MergeOctoctl(globalCfg, deployCfg)
				if effective.Backup == "off" {
					_, _ = fmt.Fprintf(eng.Err, "warning: deployment has backups disabled (x-octocompose.octoctl.backup: off)\n")
				}

				eng.SetContextResolver(op.ContextName)
				return call(ctx, backupOp, target, passArgs...)
			},
		}
	}

	return &cli.Command{
		Name:     "backup",
		Category: "Deployment",
		Usage:    "Manage volume backups via the engine's backup extension",
		Flags:    targetFlags,
		Commands: []*cli.Command{
			subcommand("create", "Create a backup of project volumes", func(ctx context.Context, b octo.Backup, target string, args ...string) error {
				return b.Create(ctx, target, args...)
			}),
			subcommand("list", "List backups of project volumes", func(ctx context.Context, b octo.Backup, target string, args ...string) error {
				return b.List(ctx, target, args...)
			}),
			subcommand("verify", "Verify a backup's restore points", func(ctx context.Context, b octo.Backup, target string, args ...string) error {
				return b.Verify(ctx, target, args...)
			}),
			subcommand("restore", "Restore project volumes from a backup", func(ctx context.Context, b octo.Backup, target string, args ...string) error {
				return b.Restore(ctx, target, args...)
			}),
			subcommand("delete", "Delete a backup or prune old backups", func(ctx context.Context, b octo.Backup, target string, args ...string) error {
				return b.Delete(ctx, target, args...)
			}),
		},
	}
}

// peelBackupFlags extracts -t/--target and -o/--operator from pass-through args,
// leaving all engine flags and positional args untouched in order.
func peelBackupFlags(args []string) (globalFlags, []string, error) {
	var flags globalFlags
	rest := make([]string, 0, len(args))

	for i := 0; i < len(args); {
		arg := args[i]
		if arg == "--" {
			rest = append(rest, args[i:]...)
			break
		}

		name, val, hasEq := strings.Cut(arg, "=")
		switch name {
		case "--target", "-t":
			v, next, err := takeFlagValue(args, i, val, hasEq)
			if err != nil {
				return flags, nil, err
			}
			if flags.targetExplicit && flags.target != v {
				return flags, nil, fmt.Errorf("%w: conflicting --target values %q and %q", octo.ErrConflictingTarget, flags.target, v)
			}
			flags.target = v
			flags.targetExplicit = true
			i = next
		case "--operator", "-o":
			v, next, err := takeFlagValue(args, i, val, hasEq)
			if err != nil {
				return flags, nil, err
			}
			if flags.operatorExplicit && flags.operator != v {
				return flags, nil, fmt.Errorf("%w: conflicting --operator values %q and %q", octo.ErrConflictingOperator, flags.operator, v)
			}
			flags.operator = v
			flags.operatorExplicit = true
			i = next
		default:
			rest = append(rest, arg)
			i++
		}
	}

	return flags, rest, nil
}
