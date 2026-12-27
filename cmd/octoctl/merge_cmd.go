package main

import (
	"context"
	"fmt"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/publish"
)

func mergeCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:      "merge",
		Usage:     "Fetch a chart PR, validate immutability and CUE charts, SSH-sign locally, push, and close the PR on the forge",
		ArgsUsage: "<pr-id>",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "repo",
				Usage: "Target chart repository (<host>/<owner>/<repo>) when running outside a local checkout",
			},
			&cli.StringFlag{
				Name:  "remote",
				Usage: "Git remote name when running inside a local checkout",
				Value: "origin",
			},
			&cli.StringFlag{
				Name:  "base",
				Usage: "Target branch to merge into (default: PR base or remote HEAD)",
			},
			&cli.StringFlag{
				Name:  "strategy",
				Usage: "Merge strategy: squash, merge, or ff",
				Value: "squash",
			},
			&cli.StringFlag{
				Name:    "message",
				Aliases: []string{"m"},
				Usage:   "Custom commit message for squash or merge",
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Run fetch, merge, immutability, CUE, and signer checks without pushing",
			},
			&cli.BoolFlag{
				Name:    "yes",
				Aliases: []string{"y"},
				Usage:   "Skip interactive confirmation prompts (merge summary and pull)",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() != 1 {
				return fmt.Errorf("usage: octoctl octo chart merge [options] <pr-id>")
			}

			return publish.Merge(ctx, eng, publish.MergeOptions{
				PRArg:     cmd.Args().Get(0),
				Repo:      cmd.String("repo"),
				Remote:    cmd.String("remote"),
				RemoteSet: cmd.IsSet("remote"),
				Base:      cmd.String("base"),
				Strategy:  cmd.String("strategy"),
				Message:   cmd.String("message"),
				DryRun:    cmd.Bool("dry-run"),
				Yes:       cmd.Bool("yes"),
			})
		},
	}
}
