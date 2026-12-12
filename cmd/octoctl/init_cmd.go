package main

import (
	"context"
	"fmt"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/initx"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/publish"
	"github.com/octocompose/octoctl/internal/shared"
)

func initCommand(eng *octo.Engine, leading globalFlags) *cli.Command {
	return &cli.Command{
		Name:      "init",
		Category:  "Deployment",
		Usage:     "Initialize a deployment from a chart, or add a target to an existing one",
		ArgsUsage: "[<chart-ref> [dir]]",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "format",
				Usage: "User config format (yaml or cue)",
			},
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
			&cli.StringFlag{
				Name:  "cache-dir",
				Usage: "Override local Git chart cache directory",
			},
			&cli.StringSliceFlag{
				Name:  "ext",
				Usage: "Chart extensions to enable (comma-separated or repeated; use \"none\" to disable defaults)",
			},
			&cli.StringFlag{
				Name:  "values",
				Usage: "Values file (YAML, or CUE with --format cue) used instead of prompting for values",
			},
			&cli.BoolFlag{
				Name:    "yes",
				Aliases: []string{"y"},
				Usage:   "Skip interactive confirmation and operator prompts",
			},
			&cli.BoolFlag{
				Name:    "force",
				Aliases: []string{"f"},
				Usage:   "Delete existing destination directory (or target dir, without <chart-ref>) before initializing",
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Preview initialization without deleting or writing files",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() == 0 {
				if cmd.String("format") != "" || len(cmd.StringSlice("ext")) > 0 || cmd.String("cache-dir") != "" || cmd.String("values") != "" {
					return fmt.Errorf("--format, --ext, --cache-dir, and --values require <chart-ref>")
				}
				targetName, explicitOp, err := parseInitTargetFlags(leading, cmd)
				if err != nil {
					return err
				}
				return initx.Target(ctx, eng, initx.TargetOptions{
					TargetName: targetName,
					ExplicitOp: explicitOp,
					Yes:        cmd.Bool("yes"),
					Force:      cmd.Bool("force"),
					DryRun:     cmd.Bool("dry-run"),
				})
			}
			if cmd.NArg() <= 2 {
				targetName, explicitOp, err := parseInitTargetFlags(leading, cmd)
				if err != nil {
					return err
				}
				destDir := eng.Cwd
				if cmd.NArg() == 2 {
					destDir = shared.ResolvePath(eng.Cwd, cmd.Args().Get(1))
				}
				return initx.UserDeployment(ctx, eng, initx.DeployOptions{
					ChartArg:   cmd.Args().Get(0),
					DestDir:    destDir,
					TargetName: targetName,
					ExplicitOp: explicitOp,
					Format:     cmd.String("format"),
					Ext:        cmd.StringSlice("ext"),
					Values:     cmd.String("values"),
					CacheDir:   cmd.String("cache-dir"),
					Yes:        cmd.Bool("yes"),
					Force:      cmd.Bool("force"),
					DryRun:     cmd.Bool("dry-run"),
				})
			}
			return fmt.Errorf("usage: octoctl octo init [<chart-ref> [dir]]")
		},
	}
}

func chartInitCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:      "init",
		Usage:     "Scaffold a new chart directory (or a charts monorepo root with --repo, or a vendor octo/ module with --vendor)",
		ArgsUsage: "<dir>",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "repo",
				Usage: "Scaffold a charts monorepo root (cue.mod/, signers/, packages/library/, apps/)",
			},
			&cli.BoolFlag{
				Name:  "vendor",
				Usage: "Scaffold an octo/ module root (cue.mod/, signers/, v1.0.0/r1/) inside a vendor repo",
			},
			&cli.StringFlag{
				Name:  "module",
				Usage: "CUE module path for --repo or a standalone chart; with --vendor, defaults to <origin host>/<owner>/<repo>/octo",
				Value: "github.com/octocompose/charts",
			},
			&cli.BoolFlag{
				Name:    "force",
				Aliases: []string{"f"},
				Usage:   "Delete existing destination directory before initializing",
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Preview initialization without deleting or writing files",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() != 1 {
				return fmt.Errorf("usage: octoctl octo chart init [--repo|--vendor] <dir>")
			}
			if cmd.Bool("repo") && cmd.Bool("vendor") {
				return fmt.Errorf("--repo and --vendor are mutually exclusive")
			}
			dir := shared.ResolvePath(eng.Cwd, cmd.Args().Get(0))
			if cmd.Bool("repo") {
				return initx.ChartsRepo(ctx, eng, dir, cmd.String("module"), cmd.Bool("force"), cmd.Bool("dry-run"))
			}
			if cmd.Bool("vendor") {
				return initx.VendorModule(ctx, eng, dir, cmd.String("module"), cmd.IsSet("module"), cmd.Bool("force"), cmd.Bool("dry-run"))
			}
			return initx.Chart(ctx, eng, dir, cmd.String("module"), cmd.Bool("force"), cmd.Bool("dry-run"))
		},
	}
}

func chartVersionCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:      "version",
		Usage:     "Copy an existing <semver>/r<N> chart dir to a new revision or version; without <new-ver> reports open PRs, local changes, and the upstream image tag, then prompts",
		ArgsUsage: "<from-dir> [new-ver]",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:    "force",
				Aliases: []string{"f"},
				Usage:   "Delete existing destination directory before copying",
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Preview version creation without deleting or writing files",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() < 1 || cmd.NArg() > 2 {
				return fmt.Errorf("usage: octoctl octo chart version <from-dir> [new-ver]")
			}
			return publish.ChartVersion(ctx, eng, publish.VersionOptions{
				FromDir: shared.ResolvePath(eng.Cwd, cmd.Args().Get(0)),
				NewVer:  cmd.Args().Get(1),
				Force:   cmd.Bool("force"),
				DryRun:  cmd.Bool("dry-run"),
			})
		},
	}
}

func chartPackageCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:      "package",
		Usage:     "Print a library package's tag bindings, versions, and channels (package.cue + <semver>/r<N>/version.cue)",
		ArgsUsage: "<package-dir>",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "json",
				Usage: "Print the package as JSON (tags with resolved images, versions with variants, channels)",
			},
		},
		Action: func(_ context.Context, cmd *cli.Command) error {
			if cmd.NArg() != 1 {
				return fmt.Errorf("usage: octoctl octo chart package <package-dir>")
			}
			return publish.ChartPackage(eng, publish.PackageOptions{
				Dir:  shared.ResolvePath(eng.Cwd, cmd.Args().Get(0)),
				JSON: cmd.Bool("json"),
			})
		},
	}
}

// parseInitTargetFlags resolves the merged --target/--operator flags for octo
// init. A named target carries its operator as --target <name>@<op>; --operator
// serves the default name only, so giving both is an error.
func parseInitTargetFlags(leading globalFlags, cmd *cli.Command) (string, string, error) {
	targetArg, operatorArg, err := mergeOctoFlags(leading, cmd)
	if err != nil {
		return "", "", err
	}
	if targetArg != "" && operatorArg != "" {
		return "", "", fmt.Errorf("cannot combine --target and --operator (use --target <name>@<operator>)")
	}

	return octo.ParseTargetArg(targetArg, operatorArg)
}
