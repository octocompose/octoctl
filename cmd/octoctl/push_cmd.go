package main

import (
	"context"
	"fmt"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/publish"
	"github.com/octocompose/octoctl/internal/shared"
)

func pushCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:      "push",
		Usage:     "Validate, verify immutability and signer, SSH-sign, push a publish branch, and open a PR",
		ArgsUsage: "<version-dir>",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Run all validation, immutability, and signer checks without committing or pushing",
			},
			&cli.StringFlag{
				Name:  "remote",
				Usage: "Git remote to verify immutability against, push the publish branch to, and open the PR on",
				Value: "origin",
			},
			&cli.StringFlag{
				Name:  "base",
				Usage: "PR target branch (default: remote HEAD)",
			},
			&cli.StringFlag{
				Name:  "title",
				Usage: "PR title (default: chore(charts): publish <version-dir>)",
			},
			&cli.StringFlag{
				Name:  "body",
				Usage: "PR body (default: validation summary)",
			},
			&cli.BoolFlag{
				Name:  "draft",
				Usage: "Open the PR as a draft",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() != 1 {
				return fmt.Errorf("usage: octoctl octo chart push [--dry-run] [--base <branch>] <version-dir|repo-dir>")
			}

			return publish.Push(ctx, eng, publish.PushOptions{
				VersionDir: shared.ResolvePath(eng.Cwd, cmd.Args().Get(0)),
				Remote:     cmd.String("remote"),
				Base:       cmd.String("base"),
				Title:      cmd.String("title"),
				Body:       cmd.String("body"),
				Draft:      cmd.Bool("draft"),
				DryRun:     cmd.Bool("dry-run"),
			})
		},
	}
}
