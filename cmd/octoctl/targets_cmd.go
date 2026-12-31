package main

import (
	"context"
	"fmt"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/shared"
)

func targetsCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:      "targets",
		Category:  "Deployment",
		Usage:     "List the deployment's targets",
		ArgsUsage: " ",
		Action: func(_ context.Context, _ *cli.Command) error {
			root, err := shared.DeploymentRepoRoot(eng.Cwd)
			if err != nil {
				return err
			}
			targets, err := octo.Targets(root)
			if err != nil {
				return err
			}
			for _, target := range targets {
				_, err := fmt.Fprintln(eng.Out, target)
				if err != nil {
					return err
				}
			}
			return nil
		},
	}
}
