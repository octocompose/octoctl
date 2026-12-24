package main

import (
	"context"
	"os"
	"strings"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/shared"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/upgrade"
)

func upgradeCommand(eng *octo.Engine, leading globalFlags) *cli.Command {
	return &cli.Command{
		Name:     "upgrade",
		Category: "Deployment",
		Usage:    "Safely step a deployment across chart versions with preflight rendering",
		Flags: []cli.Flag{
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
			&cli.BoolFlag{
				Name:  "keep-failed",
				Usage: "Keep the failed step's rendered build and its decrypted secrets on disk for inspection",
			},
			&cli.BoolFlag{
				Name:  "no-backup",
				Usage: "Skip taking a data backup before upgrading",
			},
			&cli.BoolFlag{
				Name:  "force",
				Usage: "Run manual-gated lifecycle steps even when no version steps are planned",
			},
			&cli.StringFlag{
				Name:  "cache-dir",
				Usage: "Override local Git chart cache directory",
			},
			progressFlag(),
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
				cacheDir, err = octogit.DefaultCacheDir()
				if err != nil {
					return err
				}
			}

			var goal shared.Version
			rawTo := strings.TrimSpace(cmd.String("to"))
			if rawTo != "" {
				goal, err = shared.ParseVersion(rawTo)
				if err != nil {
					return err
				}
			}

			return upgrade.Run(ctx, eng, upgrade.Options{
				Target:          target,
				OpName:          op.Name(),
				CacheDir:        cacheDir,
				Goal:            goal,
				ChartSel:        strings.TrimSpace(cmd.String("chart")),
				DryRun:          cmd.Bool("dry-run"),
				KeepFailed:      cmd.Bool("keep-failed"),
				NoBackup:        cmd.Bool("no-backup"),
				Force:           cmd.Bool("force"),
				ContextResolver: op.ContextName,
			})
		},
	}
}
