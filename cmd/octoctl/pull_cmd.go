package main

import (
	"context"
	"os"
	"strings"

	octogit "github.com/octocompose/octo/git"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/verify"
)

func pullCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:     "pull",
		Category: "Deployment",
		Usage:    "Fetch chart sources, verify SSH-signed commits, and advance octocompose/sources pins (or sync any repo via --repo)",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "cache-dir",
				Usage: "Override local Git chart cache directory",
			},
			&cli.StringFlag{
				Name:  "repo",
				Usage: "Chart repository (<host>/<owner>/<repo>): only this pinned source, or the repo to pull standalone",
			},
			progressFlag(),
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			repoFilter := strings.TrimSpace(cmd.String("repo"))

			cacheDir, err := resolveCacheDir(cmd)
			if err != nil {
				return err
			}

			return verify.Pull(ctx, eng, verify.PullOptions{
				RepoFilter: repoFilter,
				CacheDir:   cacheDir,
			})
		},
	}
}

func resolveCacheDir(cmd *cli.Command) (string, error) {
	cacheDir := cmd.String("cache-dir")
	if cacheDir == "" {
		cacheDir = strings.TrimSpace(os.Getenv("OCTOCOMPOSE_CACHE_DIR"))
	}
	if cacheDir == "" {
		var err error
		cacheDir, err = octogit.DefaultCacheDir()
		if err != nil {
			return "", err
		}
	}

	return cacheDir, nil
}
