package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/verify"
)

func verifyCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:     "verify",
		Category: "Deployment",
		Usage:    "Verify pinned chart sources, or a whole chart repo (--repo): every commit on every ref against its own signers/, plus CUE validation of all chart versions at the tip",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "cache-dir",
				Usage: "Override local Git chart cache directory",
			},
			&cli.StringFlag{
				Name:  "repo",
				Usage: "Chart repository (<host>/<owner>/<repo>): only this pinned source, or the repo to verify standalone",
			},
			&cli.StringFlag{
				Name:  "dir",
				Usage: "Local directory to vet (module-wide CUE vet + chart validation, no git/trust checks)",
			},
			progressFlag(),
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			repoFilter := strings.TrimSpace(cmd.String("repo"))
			dirFilter := strings.TrimSpace(cmd.String("dir"))
			if dirFilter != "" && repoFilter != "" {
				return fmt.Errorf("--dir and --repo are mutually exclusive")
			}
			if dirFilter != "" {
				return verify.LocalDir(eng, shared.ResolvePath(eng.Cwd, dirFilter))
			}

			cacheDir, err := resolveCacheDir(cmd)
			if err != nil {
				return err
			}

			return verify.Pinned(ctx, eng, verify.Options{
				RepoFilter: repoFilter,
				CacheDir:   cacheDir,
			})
		},
	}
}
